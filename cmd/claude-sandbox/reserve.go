package main

// Race-free launch reservation (CS-SESS-048..054, CS-LNCH-057). The instance
// noun and the pid class are chosen from what discovery sees, and a container
// becomes visible to discovery only once it exists. So the choice and the
// "docker create" that makes it visible run inside one short, host-wide
// critical section; the container is then started with "docker start -ai"
// outside it, as a child the launcher waits on (CS-LNCH-085). Image builds
// happen before the lock is taken, never under it.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kmacmcfarlane/claude-sandbox/internal/clients"
	"github.com/kmacmcfarlane/claude-sandbox/internal/execx"
	"github.com/kmacmcfarlane/claude-sandbox/internal/globalcfg"
	"github.com/kmacmcfarlane/claude-sandbox/internal/hostdirs"
	"github.com/kmacmcfarlane/claude-sandbox/internal/launch"
	"github.com/kmacmcfarlane/claude-sandbox/internal/oomreport"
	"github.com/kmacmcfarlane/claude-sandbox/internal/resumeguard"
	"github.com/kmacmcfarlane/claude-sandbox/internal/sessions"
)

// exitResumeLive is the exit status of a launch refused because the
// conversation it resumes is already open elsewhere (CS-SESS-065). 0-3 are
// taken (3 = a decision needs a terminal, exitDecisionRequired).
const exitResumeLive = 4

// staleReservationAge is how old a created-but-never-started container must be
// before a launch treats it as an orphan (CS-SESS-052). Create-to-start takes
// milliseconds, so this leaves orders of magnitude of slack.
const staleReservationAge = 60 * time.Second

// maxCreateAttempts bounds the re-pick-and-retry on a create name conflict
// (CS-SESS-053). Launchers holding the lock cannot conflict with each other, so
// needing more than a couple of attempts means something outside the launcher
// keeps taking names, and failing loudly beats looping.
const maxCreateAttempts = 3

// minReclaimAge is how old a never-started ralph container must be before a
// launch reclaims its fixed name (CS-SESS-053). The lock does not cover the
// gap between a launcher's create and its docker start, so a younger
// holder may be a live launch about to start; removing it would be worse than
// failing. Ten seconds still covers a person retrying after a failed start.
const minReclaimAge = 10 * time.Second

// unlockedWarning is printed when the launch proceeds without the lock. It is
// explicit about the gap: docker refuses a duplicate NAME, so the create
// conflict retry still keeps nouns unique, but nothing refuses a duplicate
// pid class, so a concurrent launch can pick the same one.
const unlockedWarning = "Warning: could not take the launch lock (%s); launching without it. " +
	"Container names stay unique (docker refuses a duplicate), but a launch running at the same moment " +
	"may get the same pid class, and one of the two sessions would then be missing from /peers. " +
	"The shared peer registry's root is not protected either: while the old root drains, " +
	"a launch at the same moment may choose the other one.\n"

// acquireLaunchLock takes the host launch lock and returns its release. A lock
// that cannot be taken warns and degrades to an unserialized launch rather
// than blocking one (the discovery-failure precedent) — except for a launch
// resuming a conversation (resume != "") or continuing one (continueIn, the
// directory, != ""), whose guard means nothing without the lock: it refuses
// with exit 2 instead (CS-SESS-069, CS-SESS-094).
func acquireLaunchLock(env *Env, home, resume, continueIn string) (func(), error) {
	unlocked := func(why any) (func(), error) {
		if resume != "" {
			return nil, exitErr(2, "Error: could not take the launch lock (%v); not resuming %s unserialized.", why, resume)
		}
		if continueIn != "" {
			return nil, exitErr(2, "Error: could not take the launch lock (%v); not continuing in %s unserialized.", why, continueIn)
		}
		fmt.Fprintf(env.Err, unlockedWarning, why)
		return func() {}, nil
	}
	lock := env.Lock
	if lock == nil {
		if home == "" {
			// A relative lock path would lock per working directory, i.e. not at all.
			return unlocked("no home directory")
		}
		lock = launch.FileLock{Path: launch.LaunchLockPath(home)}
	}
	release, err := lock.Acquire()
	if err != nil {
		return unlocked(err)
	}
	return release, nil
}

func (env *Env) now() time.Time {
	if env.Now != nil {
		return env.Now()
	}
	return time.Now()
}

// reserveContainer runs the critical section and returns the plan of the
// container it created. in carries everything but the per-session picks;
// in.Instance is the noun picked before the image build (CS-SESS-054).
// shadowRoot is where its shadow directory is made (Env.shadowRoot,
// CS-LNCH-161; "" = the temp root).
func reserveContainer(env *Env, in launch.Inputs, wt worktreeChoice, ralph bool, shadowRoot string) (plan *launch.Plan, err error) {
	continueIn := ""
	if in.Continue {
		continueIn = in.ProjectDir
	}
	release, err := acquireLaunchLock(env, in.Home, in.Resume, continueIn)
	if err != nil {
		return nil, err
	}
	defer release()

	// One shadow directory across attempts, so a retry rewrites the same files
	// instead of leaving a temp directory per attempt behind. Made under the
	// lock (CS-LNCH-080): a launch holding the lock then never sees another
	// launch's directory before that launch's create, and so cannot sweep it.
	if in.TempDir == "" {
		d, derr := launch.NewShadowDir(shadowRoot)
		if derr != nil {
			return nil, derr
		}
		in.TempDir = d
		// CS-LNCH-083: a launch that fails before its container exists leaves
		// nothing behind. A successful reservation keeps the directory: the
		// container mounts it. startReserved removes it once the container
		// died (CS-LNCH-094); otherwise a later launch's sweep does.
		defer func() {
			if err != nil {
				os.RemoveAll(d)
			}
		}()
	}

	// CS-LNCH-185..187: the launcher network, once per launch, under the
	// lock and before the first discovery and create; a re-pick reuses it.
	// Never fails the launch: a problem warns and leaves Network "".
	if in.NetworkWanted {
		in.Network = launch.EnsureNetwork(env.Runner, env.Err)
	}
	reEnsured := false    // CS-LNCH-190: the network is ensured again at most once
	agentRetried := false // CS-LNCH-251: a create without the agent at most once

	instance := in.Instance
	var lost []string // nouns a create conflict proved taken
	reclaimed := false
	conflicts := 0 // attempts that ended in a name conflict (CS-SESS-053)
	for attempt := 1; ; attempt++ {
		found, removing, derr := discoverForReservation(env)
		if in.Resume != "" {
			// CS-SESS-065..069: under the lock, before the create, on every
			// attempt, so a launch racing this one is seen by its label.
			if err := guardResume(env, in, found, derr); err != nil {
				return nil, err
			}
		}
		if attempt == 1 {
			// After discovery, so the directories of the stale reservations it
			// just removed are already unreferenced.
			pruneShadowDirs(env, in.TempDir, in.Home)
			// CS-DIR-029: what dead clients left; nothing when discovery failed.
			pruneClients(env, found, removing, derr)
		}
		project := sessions.ForProject(found, in.ProjectDir)

		if !ralph {
			taken := append(append(launch.ExistingWorktrees(wt.Root), sessions.Instances(project)...), lost...)
			held := slices.Contains(taken, instance)
			if in.KeepInstance {
				// CS-LNCH-218: a restart keeps its noun — the worktree of
				// that name is the one it reopens — unless a container,
				// one docker is still removing included, holds it.
				held = slices.Contains(append(append(sessions.Instances(project),
					sessions.Instances(sessions.ForProject(removing, in.ProjectDir))...), lost...), instance)
			}
			if held {
				picked := sessions.PickNoun(append(taken, instance), nil)
				switch {
				case in.KeepInstance:
					fmt.Fprintf(env.Out, "'%s' is still being removed; using '%s'.\n", instance, picked)
					in.KeepInstance = false
				case attempt == 1:
					fmt.Fprintf(env.Out, "Instance '%s' was taken by a concurrent launch; using '%s'.\n", instance, picked)
				}
				instance = picked
				if name := wt.nameFor(instance, false); name != in.Worktree {
					if b := wt.banner(name); b != "" {
						fmt.Fprintln(env.Out, b)
					}
				}
			}
			in.Instance = instance
		}
		in.Worktree = wt.nameFor(instance, ralph)
		if in.Continue {
			// CS-SESS-093/094: under the lock, before the create, on every
			// attempt, once the worktree name is final.
			if err := guardContinue(env, in, wt.Root, found, derr); err != nil {
				return nil, err
			}
		}
		in.PIDClass = pidClassFrom(found)
		// CS-DIR-010..015: the peers root, from the same discovery and under
		// the same lock, so every launcher on the host agrees on it.
		pr := peerRootFrom(env.Getenv, in.Home, found, removing, derr)
		in.PeerRoot = &pr

		if attempt > 1 {
			// Build's warnings and banners were printed on the first attempt.
			in.Out, in.Err = io.Discard, io.Discard
		}
		plan, err = launch.Build(in)
		if err != nil {
			return nil, err
		}
		err = plan.Reserve(env.Runner, in.ProjectDir, env.Err)
		if err == nil {
			// CS-LNCH-195: the display target, then the helper, right after
			// the create, so the helper's first read finds the target.
			startClipboardBridge(env, plan, in.ClipboardTarget)
			return plan, nil
		}
		var ce *launch.CreateError
		if in.Network != "" && !reEnsured && errors.As(err, &ce) && ce.NetworkMissing() {
			// CS-LNCH-190: pruned between the ensure step and the create.
			// Not a name conflict, so not counted against maxCreateAttempts.
			reEnsured = true
			in.Network = launch.EnsureNetwork(env.Runner, env.Err)
			continue
		}
		if !agentRetried && errors.As(err, &ce) && ce.BindSourceMissing(plan.SSHAgentSource) {
			// CS-LNCH-251: the daemon runs elsewhere (Docker Desktop, colima,
			// a remote context). Once, without the agent: the next Build
			// drops the --mount and -e SSH_AUTH_SOCK, empties the evidence,
			// drops "ssh-agent=" from the access label and records the
			// outcome stooddown; the hash (the WANTED forward) is unchanged.
			// Not a name conflict, so not counted against maxCreateAttempts.
			agentRetried = true
			fmt.Fprintln(env.Err, launch.SSHAgentRetryWarning(plan.SSHAgentSource))
			in.SSHAgent.Outcome = launch.SSHAgentStoodDown
			continue
		}
		if !errors.Is(err, launch.ErrNameConflict) {
			return nil, exitErr(2, "Error: %v", err)
		}
		if ralph {
			// A fixed name cannot be re-picked. If the holder never started — a
			// reservation whose "docker start" failed (no TTY, a mount or OCI
			// error), which the launcher does not clean up after — it is
			// reclaimed at once rather than blocking ralph until the 60 s stale
			// cleanup. Once only: a second conflict is a real concurrent owner.
			// Only a holder old enough not to be a concurrent launch still
			// between its create and its start (see minReclaimAge).
			state, created := sessions.Inspect(env.Runner, plan.ContainerName)
			old := !created.IsZero() && env.now().Sub(created) > minReclaimAge
			if !reclaimed && state == sessions.StateCreated && old &&
				sessions.RemoveReservation(env.Runner, plan.ContainerName) == nil {
				reclaimed = true
				fmt.Fprintf(env.Err, "Removed %s: an earlier launch created it but it never started.\n", plan.ContainerName)
				continue
			}
			return nil, exitErr(2, "Error: a ralph container (%s) already exists for this project. "+
				"If it is running, stop it or wait for it to finish; if a ralph launch just failed to start, "+
				"its never-started container is reclaimed automatically once it is %s old, so retry in a few seconds.",
				plan.ContainerName, minReclaimAge)
		}
		conflicts++
		if conflicts >= maxCreateAttempts {
			return nil, exitErr(2, "Error: container name %s is already in use; gave up after %d attempts to reserve a free instance name.", plan.ContainerName, conflicts)
		}
		if !in.KeepInstance {
			fmt.Fprintf(env.Err, "Container name %s was taken during launch; picking another instance.\n", plan.ContainerName)
		}
		lost = append(lost, instance)
	}
}

// discoverForReservation lists every sandbox container on the host, created
// reservations included (CS-SESS-050), and removes the stale reservations
// among them (CS-SESS-052). Discovery failing must not block a launch: the
// picks then fall back to random, as they always have. removing are the
// exited --rm rows docker is still removing, listed for the peers-root pin
// only (CS-DIR-011).
func discoverForReservation(env *Env) (found, removing []sessions.Session, err error) {
	// Uncounted: session counts are not needed to pick, and counting would run
	// one docker top per running sandbox inside the critical section.
	found, removing, err = sessions.DiscoverForLaunch(env.Runner)
	if err != nil {
		// The error matters to the resume guard and the peers root, which
		// both fail closed (CS-SESS-069, CS-DIR-014).
		return nil, nil, err
	}
	stale := sessions.Stale(found, env.now(), staleReservationAge)
	if len(stale) == 0 {
		return found, removing, nil
	}
	removed := map[string]bool{}
	for _, s := range stale {
		if sessions.RemoveReservation(env.Runner, s.Name) == nil {
			fmt.Fprintf(env.Err, "Removed stale reservation %s (created but never started).\n", s.Name)
			removed[s.Name] = true
		}
	}
	return slices.DeleteFunc(found, func(s sessions.Session) bool { return removed[s.Name] }), removing, nil
}

// peerRootFrom chooses the shared peer registry's root (CS-DIR-010..015) from
// the bind sources of every row discovery returned.
func peerRootFrom(getenv func(string) string, home string, found, removing []sessions.Session, derr error) launch.PeerRootChoice {
	var mounts [][]string
	for _, s := range append(slices.Clip(found), removing...) {
		mounts = append(mounts, s.Mounts)
	}
	return launch.ChoosePeerRoot(home, mounts, derr, !hostdirs.InSandbox(getenv))
}

// guardResume refuses a launch that would resume a conversation already open
// elsewhere (CS-SESS-065..068): exit 4, naming the holder and both ways out,
// or, when something could not be read, what — the check fails closed.
func guardResume(env *Env, in launch.Inputs, found []sessions.Session, derr error) error {
	v := resumeguard.Check{
		ID: in.Resume, Sessions: found, DiscoveryErr: derr, Runner: env.Runner,
		Home: in.Home, ConfigDir: in.ConfigDir(), ProcRoot: env.ProcRoot, MachineIDPath: env.MachineIDPath,
	}.Run()
	if !v.Open {
		return nil
	}
	held := v.Holder != nil || v.HostPID != 0
	return &guardRefusal{err: guardMessage(in, v).(*execx.CodeError), held: held}
}

// guardRefusal is the resume guard's exit 4, saying whether a holder was
// named (held) or the guard could not tell: a restart words its line after
// the stop by it (CS-LNCH-220).
type guardRefusal struct {
	err  *execx.CodeError
	held bool
}

func (g *guardRefusal) Error() string { return g.err.Error() }
func (g *guardRefusal) Unwrap() error { return g.err }

// guardMessage is the guard's refusal text (CS-SESS-065..068).
func guardMessage(in launch.Inputs, v resumeguard.Verdict) error {
	const (
		why  = "       a second session on it would interleave writes into one transcript.\n"
		fork = "       Or fork it:    add --fork-session after -- (a new conversation id)"
	)
	switch {
	case v.Holder != nil:
		h := v.Holder
		who := h.Name
		if h.Instance != "" {
			who = "'" + h.Instance + "' (" + h.Name + ")"
		}
		msg := fmt.Sprintf("Error: conversation %s is already open in %s;\n", in.Resume, who) + why
		if h.Instance != "" && h.Mode != sessions.ModeRalph && h.Mode != sessions.ModeHeadless {
			msg += "       Attach to it:  " + attachCommand(h.Project, in.Home, h.Instance) + "\n"
		}
		return exitErr(exitResumeLive, "%s", msg+fork)
	case v.HostPID != 0:
		return exitErr(exitResumeLive, "Error: conversation %s is already open in a claude process on this host (pid %d);\n%s%s",
			in.Resume, v.HostPID, why, fork)
	}
	return exitErr(exitResumeLive, "Error: cannot tell whether conversation %s is already open elsewhere\n"+
		"       (%s), so it is not resumed a second time.\n"+
		"       Fix that and retry, or fork it: add --fork-session after --.", in.Resume, v.Reason)
}

// pidClassFrom picks the pid class for a container about to be launched
// (CS-PID-004, CS-LNCH-039), from every sandbox on the host, not just this
// project's: the peer registry in ~/.claude is shared by all of them. Ralph
// gets one too.
func pidClassFrom(found []sessions.Session) string {
	return strconv.Itoa(sessions.PickClass(sessions.Classes(found), nil))
}

// startReserved runs "docker start -ai" as the session child and waits for it
// (CS-LNCH-085), reporting an OOM kill when the session ends (CS-LNCH-089/090).
// Its exit code is the launcher's.
//
// If docker cannot be started at all, the reservation would sit as an orphan
// until the next launch's stale cleanup, so it is removed here first
// (CS-LNCH-057), and the shadow directory with it (CS-LNCH-083) — but only once
// the reservation is gone: a container that still exists may still mount it.
// A "docker start" that returned while the container is still "created"
// never ran it (a TTY, mount or OCI error, which docker has printed): the
// reservation and the directory are removed the same way, at once
// (CS-LNCH-096). After a session, the directory goes once the container's die
// event was seen (CS-LNCH-094); after a detach or a signal-initiated exit it
// stays, for a later launch's sweep.
// pre is the global-config health check launchWith ran before the create
// (CS-GCFG-001); the check after a non-headless session skips its findings
// (CS-GCFG-014).
// mark is the pane mark for the session (CS-TMUX-011), nil for none.
func startReserved(env *Env, plan *launch.Plan, headless bool, pre *globalcfg.Health, mark *paneMark) error {
	// CS-LNCH-204: the client lease, from the create's 64-hex id, before the
	// start; released on every return.
	kind := clients.KindPrimary
	if headless {
		kind = clients.KindSDK
	}
	lease := takeLease(env, plan.ContainerID, kind)
	defer lease.Release()
	o := sessionOpts{
		lease:    lease,
		kind:     reservedSession,
		fallback: oomreport.Limit{Value: plan.MemoryLimit, Source: plan.MemoryLimitSource},
		headless: headless,
		mark:     mark,
		// CS-LNCH-206/210: the label's choice (keep for ralph, headless),
		// and only where the helper can see the clients.
		endOnHangup: plan.OnHangup == launch.OnHangupEnd && !headless && hangupApplies(env),
	}
	if !headless {
		// CS-GCFG-001: not headless — an SDK client SIGTERMs right after the
		// result, and the next launch's check catches the damage.
		o.after = func() { checkGlobalConfig(env, pre) }
	}
	if env.restart != nil {
		// CS-LNCH-220: the restart's watcher and its log line, right before
		// the session child; its signal handlers end there.
		o.onChild = env.restart.onChild(env, plan)
	}
	if env.restore != nil && env.restore.onReserved != nil {
		// CS-TMUX-061/062: a restore resume watches its new session come up
		// and keeps its pending row when the session ends early.
		onChild, keep := env.restore.onReserved(plan)
		o.onChild = onChild
		if mark != nil {
			mark.keepUnlessReady = keep
			// Answer 90 a: an early end that crashed leaves the row crashed;
			// the restore words its line from this.
			hooks := env.restore
			mark.onEarlyCrash = func(c crashEnd) { hooks.crash = &c }
		}
	}
	end, err := runSession(env, plan.StartCmd(), plan.ContainerName, o)
	if err != nil || end.neverStarted {
		removeReservation(env, plan)
		if err != nil {
			return err
		}
	}
	if end.gone && plan.ShadowDir != "" {
		os.RemoveAll(plan.ShadowDir)
	}
	return sessionExit(end.code)
}

// detachedSettle is how long a --detach launch watches its container after
// "docker start" returned (CS-LNCH-119). Without -a, docker start returns once
// the process exists; a claude that exits at once (a bad passthrough flag, an
// entrypoint failure) dies within it, and with --rm its container and output
// are gone before anyone could attach. DieWait is the precedent.
var detachedSettle = oomreport.DieWait

// startDetached starts the reserved container without attaching to it
// (CS-LNCH-113): a plain "docker start", no session child, and no OOM report
// for the session's life — nobody is attached to see one. The launcher
// watches the container's die events for detachedSettle only, then checks it
// is still up (CS-LNCH-119), and exits 0 with the command that attaches.
//
// The shadow directory stays (CS-LNCH-117): the running container mounts it,
// and no launcher is left to see its die (CS-LNCH-094). Once the --rm
// container is gone, a later launch's sweep removes it (CS-LNCH-081). A die
// seen during the settle removes it at once, as CS-LNCH-094 does. A start that
// failed, or that left the container "created", is cleaned up as an attached
// one is (CS-LNCH-116): the reservation, then — only once it is gone — the
// directory.
func startDetached(env *Env, plan *launch.Plan, projectDir, home string) error {
	// Subscribed before the start, from a moment before it, so a die at once
	// cannot be missed; matched by exact name (CS-LNCH-087/095).
	w := oomreport.Start(env.Runner, plan.ContainerName, env.now())
	defer w.Stop()

	err := env.Runner.Run(execx.Cmd{
		Name: "docker", Args: plan.DetachedStartArgs(),
		// docker echoes the container name on stdout; its errors go to stderr.
		Stdout: io.Discard, Stderr: env.Err,
	})
	if err != nil {
		removeReservation(env, plan)
		if code := execx.ExitCode(err); code > 0 {
			return sessionExit(code)
		}
		return exitErr(2, "Error: docker start %s: %v", plan.ContainerName, err)
	}

	who := plan.ContainerName
	if plan.Instance != "" {
		who = "'" + plan.Instance + "' (" + plan.ContainerName + ")"
	}
	died := func(detail string) error {
		return exitErr(1, "Error: %s stopped right after it started (%s); its output went with it. "+
			"Rerun without --detach to see why.", who, detail)
	}

	settleStart := time.Now()
	o, _ := w.Await(detachedSettle, oomreport.Died, nil)
	if o.Died && o.ExitCode == oomreport.OOMExit && o.OOMKills == 0 {
		// The daemon may publish the oom after the die it caused (AwaitDeath).
		o, _ = w.Await(oomreport.OOMGrace, oomreport.SawOOM, nil)
	}
	if !o.Died {
		// A stream that ended early (the subscription failed or died) must not
		// shorten the settle: the inspect still comes detachedSettle in.
		if rest := detachedSettle - time.Since(settleStart); rest > 0 {
			time.Sleep(rest)
		}
	}
	if o.Died {
		// A --rm container that died is gone: nothing mounts the directory.
		if plan.ShadowDir != "" {
			os.RemoveAll(plan.ShadowDir)
		}
		detail := fmt.Sprintf("exit %d", o.ExitCode)
		if o.OOMKills > 0 {
			detail += ", killed by the OOM killer"
		}
		if o.ExitCode == globalcfg.ExitLink {
			// CS-GCFG-040: the container's output went with it, so the
			// explanation is all the operator gets.
			fmt.Fprint(env.Err, globalcfg.ExitMessage(plan.ContainerName))
		}
		return died(detail)
	}
	switch state, _ := sessions.Inspect(env.Runner, plan.ContainerName); state {
	case "running", "paused", "restarting":
	case sessions.StateCreated:
		if removeReservation(env, plan) {
			return exitErr(1, "Error: docker start %s returned but the container never ran; removed it.", plan.ContainerName)
		}
		return exitErr(1, "Error: docker start %s returned but the container never ran; removing it failed, so a later launch will.", plan.ContainerName)
	case "":
		return died("the container is gone")
	default:
		return died("state " + state)
	}

	fmt.Fprintf(env.Out, "Started %s in the background.\n", who)
	if plan.Instance != "" {
		fmt.Fprintf(env.Out, "Attach: %s   (detach again with %s)\n",
			attachCommand(projectDir, home, plan.Instance), plan.DetachKeys)
	}
	return nil
}

// removeReservation removes a never-started container and then, only once it
// is gone, the launch's shadow directory: a container that still exists may
// still mount it (CS-LNCH-057/083/096). It reports whether the container was
// removed.
func removeReservation(env *Env, plan *launch.Plan) bool {
	// CS-LNCH-195: the helper goes with the reservation.
	stopClipboardHelper(plan)
	if sessions.RemoveReservation(env.Runner, plan.ContainerName) != nil {
		return false
	}
	if plan.ShadowDir != "" {
		os.RemoveAll(plan.ShadowDir)
	}
	return true
}

// shellSafe is the set of characters a path can hold unquoted.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9._/+@:=,-]+$`)

// attachCommand is the copy-paste command that attaches to instance: "--attach"
// looks only at the current project's sessions (CS-SESS-030), so it is
// prefixed with "cd <project> &&" — $HOME shortened to ~, shell-quoted when
// needed. The same shape bin/notify-webhook builds (CS-LNCH-111): the cd is
// omitted for a path that is not absolute, is longer than 300 bytes, or holds
// a control character, a backtick or a backslash (fish honours \' inside
// single quotes, so no quoting is safe for it).
func attachCommand(projectDir, home, instance string) string {
	cmd := "claude-sandbox --attach=" + instance
	if !strings.HasPrefix(projectDir, "/") || len(projectDir) > 300 ||
		strings.ContainsAny(projectDir, "`\\\x7f") || strings.IndexFunc(projectDir, func(r rune) bool { return r < 0x20 }) >= 0 {
		return cmd
	}
	shq := func(p string) string {
		if shellSafe.MatchString(p) {
			return p
		}
		return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
	}
	path := shq(projectDir)
	if home != "" && home != "/" {
		if projectDir == home {
			path = "~"
		} else if rest, ok := strings.CutPrefix(projectDir, home+"/"); ok {
			path = "~/" + shq(rest)
		}
	}
	return "cd " + path + " && " + cmd
}

// pruneShadowDirs removes the shadow directories of earlier launches that no
// container uses any more (CS-LNCH-081). It runs under the launch lock and
// never blocks the launch: every failure is one warning (CS-LNCH-082). On the
// host it also sweeps the directories nested launches made under the config
// dir (CS-LNCH-166); home is the invoking user's.
func pruneShadowDirs(env *Env, own, home string) {
	root := env.TempRoot
	if root == "" {
		root = filepath.Dir(own)
	}
	// One container listing for every root (CS-LNCH-166), run only once a
	// candidate appears.
	sweep := launch.NewShadowSweep(env.Runner)
	if _, err := sweep.Prune(root, os.Getuid(), env.now(), launch.ShadowDirMinAge, own); err != nil {
		fmt.Fprintf(env.Err, "Warning: could not clean up old shadow directories under %s: %v\n", root, err)
	}
	for _, nested := range nestedShadowSweepRoots(env.Getenv, home) {
		if filepath.Clean(nested) == filepath.Clean(root) {
			continue
		}
		fi, err := os.Lstat(nested)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			fmt.Fprintf(env.Err, "Warning: could not clean up old shadow directories under %s: %v\n", nested, err)
			continue
		case !fi.Mode().IsDir() || !ownedBy(fi, os.Getuid()):
			// Never through a symlink, never another user's directory.
			continue
		}
		if _, err := sweep.Prune(nested, os.Getuid(), env.now(), launch.ShadowDirMinAge, own); err != nil {
			fmt.Fprintf(env.Err, "Warning: could not clean up old shadow directories under %s: %v\n", nested, err)
		}
	}
}

// nestedShadowSweepRoots are the directories a nested launcher inside a
// sandbox this host launched makes its shadow directories in (CS-LNCH-161,
// 166): <CLAUDE_CODE_TMPDIR>/claude-sandbox-shadow, for the value its
// sandboxes get — this launcher's own CLAUDE_CODE_TMPDIR when set and
// absolute, and <config dir>/tmp, which CS-LNCH-034 derives. None inside a
// sandbox, which sweeps its own shadow root. Only the root itself is Lstat'ed
// (pruneShadowDirs): a symlinked PARENT (a config dir reached through a link)
// is followed by design — it is how the user reaches that directory — and
// every entry beneath is still pattern-, owner- and age-checked. Under go test a root the real
// environment would sweep panics: a fixture without HOME would otherwise
// sweep live nested sessions' directories against a faked docker ps.
func nestedShadowSweepRoots(getenv func(string) string, home string) []string {
	if hostdirs.InSandbox(getenv) {
		return nil
	}
	roots := sweepRootsFor(getenv, home)
	if testing.Testing() {
		// The real environment's roots, and the default ~/.claude one of each
		// real home whatever CLAUDE_CONFIG_DIR says.
		var real []string
		noEnv := func(string) string { return "" }
		var homes []string
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			homes = append(homes, h)
		}
		if u, err := user.Current(); err == nil && u.HomeDir != "" {
			homes = append(homes, u.HomeDir)
		}
		for _, h := range homes {
			real = append(real, sweepRootsFor(os.Getenv, h)...)
			real = append(real, sweepRootsFor(noEnv, h)...)
		}
		for _, r := range roots {
			if slices.Contains(real, r) {
				panic(fmt.Sprintf("a test would sweep the real %s; set HOME (and CLAUDE_CONFIG_DIR/CLAUDE_CODE_TMPDIR, if any) to a scratch directory", r))
			}
		}
	}
	return roots
}

// sweepRootsFor computes nestedShadowSweepRoots' candidates.
func sweepRootsFor(getenv func(string) string, home string) []string {
	cfg := getenv("CLAUDE_CONFIG_DIR")
	if cfg == "" && home != "" {
		cfg = filepath.Join(home, ".claude")
	}
	var dirs []string
	if c := getenv("CLAUDE_CODE_TMPDIR"); c != "" && filepath.IsAbs(c) {
		dirs = append(dirs, c)
	}
	if filepath.IsAbs(cfg) {
		dirs = append(dirs, filepath.Join(cfg, "tmp"))
	}
	var roots []string
	for _, d := range dirs {
		if r := filepath.Join(filepath.Clean(d), launch.NestedShadowSubdir); !slices.Contains(roots, r) {
			roots = append(roots, r)
		}
	}
	return roots
}

// ownedBy reports whether fi belongs to uid.
func ownedBy(fi os.FileInfo, uid int) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid
}
