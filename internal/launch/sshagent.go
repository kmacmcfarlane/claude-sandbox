package launch

// The shell's ssh-agent in the sandbox (CS-LNCH-247..255; investigation
// series ssh-agent, operator answer 181 c).
//
// Three steps, so nothing is resolved twice:
//   - ResolveSSHAgent decides whether the forward is WANTED and where that
//     came from (flag, env, config, default), before any image work;
//   - CheckSSHAgent, once in launchWith, outside the launch lock, settles the
//     source within one 1 s budget: an env file that assigns SSH_AUTH_SOCK
//     stands the launcher aside, else the launcher's SSH_AUTH_SOCK is
//     resolved, Lstat'ed and probed with one identities request;
//   - Build (assembleSSHAgent), once every bind is known, refuses a source
//     under a read-write -v (Rule B) or a covered target, then binds the
//     socket file at SSHAgentTarget with --mount.
//
// The WANTED value is hashed (the clipboard rule, CS-LNCH-201); the outcome
// and the source ride the claude-sandbox.sshagent label, unhashed.

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/kmacmcfarlane/claude-sandbox/internal/cascade"
	"github.com/kmacmcfarlane/claude-sandbox/internal/hostdirs"
)

const (
	// SSHAgentEnv overrides hostAccess.ssh.agent for one launch.
	SSHAgentEnv = "CLAUDE_SANDBOX_SSH_AGENT"
	// SSHAgentSourceEnv is the evidence a nested launcher acts on
	// (CS-LNCH-252): the host socket the outer launch bound, "" when none.
	SSHAgentSourceEnv = "CLAUDE_SANDBOX_SSH_AGENT_SOURCE"
	// SSHAgentTarget is where the socket is bound in every container.
	SSHAgentTarget = "/run/claude-sandbox/ssh-agent.sock"
	// LabelSSHAgent is "<outcome>:<source>" (CS-LNCH-254).
	LabelSSHAgent = "claude-sandbox.sshagent"
	// SSHAuthSock is the agent variable.
	SSHAuthSock = "SSH_AUTH_SOCK"
	// DockerDesktopAgent is Docker Desktop's VM-side agent socket, named on
	// darwin for a manual mounts: route (CS-LNCH-251).
	DockerDesktopAgent = "/run/host-services/ssh-auth.sock"
)

// The label's outcomes.
const (
	SSHAgentForward   = "forward"
	SSHAgentStoodDown = "stooddown"
	SSHAgentEnvFile   = "envfile"
	SSHAgentOff       = "off"
)

// SSHAgentDefault is the label's source when no flag, env or key decided.
const SSHAgentDefault = "default"

// SSHAgentForced is the label's source of a launch kind that never forwards
// (ralph, CS-LNCH-253): off whatever was given, so a restart or a pane mark
// never reads it as an explicit off.
const SSHAgentForced = "forced"

// SSHAgentBudget bounds the early check: resolution plus probe.
var SSHAgentBudget = time.Second

// SSHAgentOffSwitch names every off switch, for the banner and warnings.
const SSHAgentOffSwitch = "hostAccess.ssh.agent: off, --no-ssh-agent or " + SSHAgentEnv + "=0"

// SSHAgentChoice is the resolved key: whether the forward is wanted for this
// launch kind, and the source that decided ("flag", "env", "config",
// "default").
type SSHAgentChoice struct {
	Want   bool
	Source string
}

func sshAgentValue(raw string) (forward, ok bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "forward", "1", "true", "yes":
		return true, true
	case "off", "0", "false", "no":
		return false, true
	}
	return false, false
}

// SSHEnabled is the ssh host-access option as Build resolves it.
func SSHEnabled(cli *bool, getenv func(string) string, cfg *cascade.Config) bool {
	var yaml *bool
	if cfg != nil {
		yaml = cfg.HostAccess.SSH.Enabled
	}
	return resolveFlag(cli, getenv("CLAUDE_SANDBOX_HOST_ACCESS_SSH_ENABLED"), yaml)
}

// ResolveSSHAgent applies --ssh-agent/--no-ssh-agent > CLAUDE_SANDBOX_SSH_AGENT
// > hostAccess.ssh.agent > the default (CS-LNCH-247): forward for a terminal
// launch with ssh access on, else off; headless has no default; ralph never
// forwards. A bad value is an error naming the variable or source (the
// config file, cascade.KeyPathSourceOf), checked for ralph too.
func ResolveSSHAgent(cli *bool, getenv func(string) string, cfg *cascade.Config, source string, sshOn, headless, ralph bool) (SSHAgentChoice, error) {
	c := SSHAgentChoice{Source: SSHAgentDefault, Want: sshOn && !headless}
	if cli != nil {
		// The env and the key are still validated below.
		c = SSHAgentChoice{Want: *cli, Source: AccessFlag}
	}
	envSet := false
	if raw := strings.TrimSpace(getenv(SSHAgentEnv)); raw != "" {
		v, ok := sshAgentValue(raw)
		if !ok {
			return SSHAgentChoice{}, fmt.Errorf("%s=%q: must be forward or off (1/true/yes, 0/false/no)", SSHAgentEnv, raw)
		}
		envSet = true
		if cli == nil {
			c = SSHAgentChoice{Want: v, Source: AccessEnv}
		}
	}
	if cfg != nil && cfg.HostAccess.SSH.Agent != nil {
		if raw := strings.TrimSpace(*cfg.HostAccess.SSH.Agent); raw != "" {
			v, ok := sshAgentValue(raw)
			if !ok {
				if source == "" {
					source = "the config cascade"
				}
				return SSHAgentChoice{}, fmt.Errorf("hostAccess.ssh.agent: %q in %s: must be forward or off", raw, source)
			}
			if cli == nil && !envSet {
				c = SSHAgentChoice{Want: v, Source: AccessConfig}
			}
		}
	}
	if ralph {
		// CS-LNCH-253: forced off, whatever was given.
		c = SSHAgentChoice{Want: false, Source: SSHAgentForced}
	}
	return c, nil
}

// SSHAgentState is the early check's answer, carried to Build.
type SSHAgentState struct {
	SSHAgentChoice
	// Outcome is "" while the source is still to be bound (Build decides
	// forward or stooddown), else off, envfile or stooddown.
	Outcome string
	// Lexical and Resolved are the source: the launcher's SSH_AUTH_SOCK
	// cleaned, and its symlink-resolved socket (the evidence path, nested).
	Lexical, Resolved string
	// EnvFile and EnvValue name the env file whose assigning line won.
	EnvFile, EnvValue string
}

// SSHAgentCheck holds the early check's seams.
type SSHAgentCheck struct {
	// LookupEnv is the launcher's environment.
	LookupEnv func(string) (string, bool)
	// Env is the snapshot of the cascade env files.
	Env []cascade.EnvFile
	// GOOS overrides runtime.GOOS; Getuid os.Getuid.
	GOOS   string
	Getuid func() int
	// Budget overrides SSHAgentBudget.
	Budget time.Duration
	// Err takes the WARNING or Note of a stand-down; Quiet silences them.
	Err   io.Writer
	Quiet bool
}

// CheckSSHAgent settles the source once (CS-LNCH-248, 251, 252).
func CheckSSHAgent(c SSHAgentChoice, o SSHAgentCheck) SSHAgentState {
	st := SSHAgentState{SSHAgentChoice: c}
	if !c.Want {
		st.Outcome = SSHAgentOff
		return st
	}
	lookup := o.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	getenv := func(k string) string { v, _ := lookup(k); return v }
	say := func(format string, a ...any) {
		if o.Err != nil && !o.Quiet {
			fmt.Fprintf(o.Err, format+"\n", a...)
		}
	}
	standDown := func(format string, a ...any) SSHAgentState {
		say("WARNING: SSH agent not forwarded: "+format+". Turn the forward off with "+SSHAgentOffSwitch+".", a...)
		st.Outcome = SSHAgentStoodDown
		return st
	}
	// CS-LNCH-248: an assigning env-file line wins; a bare one is the shell's.
	if v, _, src, file := cascade.EnvFilesValue(o.Env, SSHAuthSock, lookup); src == cascade.EnvSourceAssign {
		st.Outcome, st.EnvFile, st.EnvValue = SSHAgentEnvFile, file, v
		return st
	}
	goos := o.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos == "darwin" {
		// CS-LNCH-251
		say("Note: SSH agent not forwarded: not supported on macOS yet. Docker Desktop offers %s: bind it with a mounts: entry and set %s to it in an env file.", DockerDesktopAgent, SSHAuthSock)
		st.Outcome = SSHAgentStoodDown
		return st
	}
	if hostdirs.InSandbox(getenv) {
		// CS-LNCH-252: only the outer's forced evidence, never a probe.
		ev := getenv(SSHAgentSourceEnv)
		if getenv(SSHAuthSock) == SSHAgentTarget && ev != "" && filepath.IsAbs(ev) && sshAgentPathProblem(ev) == "" {
			st.Lexical, st.Resolved = ev, ev
			return st
		}
		say("Note: SSH agent not forwarded: this launcher runs inside a sandbox that has no forwarded agent of its own.")
		st.Outcome = SSHAgentStoodDown
		return st
	}
	raw := getenv(SSHAuthSock)
	if raw == "" {
		if c.Source == SSHAgentDefault {
			// CS-LNCH-248: a default forward with no agent in this shell is
			// not news: silent, still stooddown.
			st.Outcome = SSHAgentStoodDown
			return st
		}
		return standDown("%s is not set in this shell", SSHAuthSock)
	}
	lexical := filepath.Clean(raw)
	if !filepath.IsAbs(lexical) {
		return standDown("%s=%q is not an absolute path", SSHAuthSock, raw)
	}
	budget := o.Budget
	if budget <= 0 {
		budget = SSHAgentBudget
	}
	deadline := time.Now().Add(budget)
	uid := os.Getuid()
	if o.Getuid != nil {
		uid = o.Getuid()
	}
	type res struct {
		path string
		err  error
	}
	ch := make(chan res, 1) // buffered: an abandoned resolution never blocks
	go func() {
		p, err := resolveAgentSocket(lexical, uid)
		ch <- res{p, err}
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	var r res
	select {
	case r = <-ch:
	case <-timer.C:
		return standDown("resolving %s=%s took longer than %s", SSHAuthSock, lexical, budget)
	}
	if r.err != nil {
		return standDown("%s=%s: %v", SSHAuthSock, lexical, r.err)
	}
	if err := ProbeSSHAgent(r.path, deadline); err != nil {
		return standDown("the agent at %s did not answer (%v)", r.path, err)
	}
	st.Lexical, st.Resolved = lexical, r.path
	return st
}

// resolveAgentSocket resolves p's symlinks and requires a socket owned by
// uid whose path holds no "," and no control or bidi character.
func resolveAgentSocket(p string, uid int) (string, error) {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	fi, err := os.Lstat(r)
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return "", fmt.Errorf("%s is not a socket", r)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != uid {
		return "", fmt.Errorf("%s is not owned by you", r)
	}
	for _, x := range []string{p, r} {
		if why := sshAgentPathProblem(x); why != "" {
			return "", fmt.Errorf("%s holds %s", x, why)
		}
	}
	return r, nil
}

// sshAgentPathProblem says why a path cannot be a --mount source.
func sshAgentPathProblem(p string) string {
	if strings.Contains(p, ",") {
		return "a comma, which --mount splits on"
	}
	if strings.Contains(p, `"`) {
		return "a double quote, which --mount's CSV parse refuses"
	}
	for _, r := range p {
		if unicode.IsControl(r) || isBidiControl(r) {
			return "a control or bidi character"
		}
	}
	return ""
}

// errNotAgent is a socket that answered an identities request with another
// message type.
var errNotAgent = errors.New("not an ssh-agent answer")

// ProbeSSHAgent sends one SSH2_AGENTC_REQUEST_IDENTITIES (type 11) and
// requires a 5-byte header of type 12 before deadline. The body (the public
// keys) is never read, nothing is allocated by its length, and the fd is
// closed on every path.
func ProbeSSHAgent(path string, deadline time.Time) error {
	left := time.Until(deadline)
	if left <= 0 {
		return os.ErrDeadlineExceeded
	}
	c, err := net.DialTimeout("unix", path, left)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetDeadline(deadline); err != nil {
		return err
	}
	if _, err := c.Write([]byte{0, 0, 0, 1, 11}); err != nil {
		return err
	}
	var h [5]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return err
	}
	if h[4] != 12 {
		return errNotAgent
	}
	return nil
}

// SSHAgentLabelValue is the claude-sandbox.sshagent label of a state.
func SSHAgentLabelValue(outcome, source string) string {
	if outcome == "" {
		outcome = SSHAgentOff
	}
	if source == "" {
		source = SSHAgentDefault
	}
	return outcome + ":" + source
}

// ParseSSHAgentLabel splits a label value; ok false for one that is not a
// known outcome and source (an older container: "").
func ParseSSHAgentLabel(v string) (outcome, source string, ok bool) {
	outcome, source, ok = strings.Cut(strings.TrimSpace(v), ":")
	if !ok {
		return "", "", false
	}
	switch outcome {
	case SSHAgentForward, SSHAgentStoodDown, SSHAgentEnvFile, SSHAgentOff:
	default:
		return "", "", false
	}
	switch source {
	case AccessFlag, AccessEnv, AccessConfig, SSHAgentDefault, SSHAgentForced:
	default:
		return "", "", false
	}
	return outcome, source, true
}

// SSHAgentMountArg is the --mount value of an applied forward.
func SSHAgentMountArg(source string) string {
	return "type=bind,source=" + source + ",target=" + SSHAgentTarget
}

// SSHAgentBanner is the one line an applied forward prints (CS-LNCH-250).
func SSHAgentBanner(source string, sshMounted bool) string {
	reach := "sessions can sign as you with every key it holds and empty or lock it, but never read a key; ~/.ssh is not mounted, so no key files and no ssh config are visible"
	if sshMounted {
		reach = "sessions can sign as you with every key it holds, pass it on to the hosts your ~/.ssh/config gives ForwardAgent, and empty or lock it, but never read a key"
	}
	return "SSH agent: forwarded (" + source + "); " + reach + ". Off: " + SSHAgentOffSwitch + "."
}

// assembleSSHAgent binds the checked socket, or stands it down (CS-LNCH-249..252).
// After every -v is known; p.SSHAgentSource is the applied source, "" for
// none, and p.SSHAgent the label.
func (in *Inputs) assembleSSHAgent(p *Plan, sshMounted bool) {
	st := in.SSHAgent
	p.SSHAgentWanted = st.Want
	outcome := st.Outcome
	defer func() {
		p.SSHAgent = SSHAgentLabelValue(outcome, st.Source)
		// CS-LNCH-252: forced on every create, so an env file cannot plant it.
		p.EnvFlags = append(p.EnvFlags, SSHAgentSourceEnv+"="+p.SSHAgentSource)
	}()
	if in.envFilesDefine(SSHAgentSourceEnv) && in.Err != nil {
		fmt.Fprintf(in.Err, "WARNING: an env file defines %s; the launcher sets it itself, and its value wins.\n", SSHAgentSourceEnv)
	}
	if in.DriftOnly || !st.Want {
		if !st.Want {
			outcome = SSHAgentOff
		}
		return
	}
	switch outcome {
	case SSHAgentEnvFile:
		// CS-LNCH-248: the env value reaches the container as written.
		if in.Out != nil {
			line := "SSH agent: not forwarded, because " + st.EnvFile + " sets " + SSHAuthSock + "."
			// An empty value names no path: nothing to reach.
			if v := st.EnvValue; v != "" && (!filepath.IsAbs(v) || !underAnyMount(p.Volumes, v)) {
				line += " The container cannot reach " + v + "; mount it with a mounts: entry."
			}
			fmt.Fprintln(in.Out, line)
		}
		return
	case "":
	default:
		return
	}
	standDown := func(format string, a ...any) {
		if in.Err != nil {
			fmt.Fprintf(in.Err, "WARNING: SSH agent not forwarded: "+format+". Turn the forward off with "+SSHAgentOffSwitch+".\n", a...)
		}
		outcome = SSHAgentStoodDown
	}
	// CS-LNCH-251: a cascade mount at, above or below the target.
	if underAnyMount(p.Volumes, SSHAgentTarget) || coversPath(p.Volumes, SSHAgentTarget) {
		standDown("a cascade mount covers %s", SSHAgentTarget)
		return
	}
	// CS-LNCH-249: Rule B, strings only.
	for _, v := range p.Volumes {
		parts := strings.Split(v, ":")
		if len(parts) < 2 || (len(parts) >= 3 && parts[2] == "ro") {
			continue
		}
		src := filepath.Clean(parts[0])
		for _, s := range []string{st.Lexical, st.Resolved} {
			if s != "" && (src == "/" || s == src || strings.HasPrefix(s, src+"/")) {
				standDown("%s lies under the read-write mount %s, through which a session could replace the socket", s, v)
				return
			}
		}
	}
	p.SSHAgentSource = st.Resolved
	outcome = SSHAgentForward
	p.EnvFlags = append(p.EnvFlags, SSHAuthSock+"="+SSHAgentTarget)
	entry := "ssh-agent=" + st.Source
	if p.Access == AccessNone || p.Access == "" {
		p.Access = entry
	} else {
		p.Access += "," + entry
	}
	if in.Out != nil {
		fmt.Fprintln(in.Out, SSHAgentBanner(st.Resolved, sshMounted))
	}
}

// BindSourceMissing reports a create refused because the agent socket is not
// where the daemon runs (Docker Desktop, colima, a remote context;
// CS-LNCH-251).
func (e *CreateError) BindSourceMissing(source string) bool {
	return source != "" && strings.Contains(e.Stderr, "bind source path does not exist") && strings.Contains(e.Stderr, source)
}

// SSHAgentRetryWarning is the one line of the create retry (CS-LNCH-251).
func SSHAgentRetryWarning(source string) string {
	return "WARNING: SSH agent not forwarded: the Docker daemon cannot see " + source +
		" (it runs elsewhere: Docker Desktop, colima or a remote context); launching without it. Turn the forward off with " + SSHAgentOffSwitch + "."
}
