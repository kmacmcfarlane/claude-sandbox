package launch_test

// Spec: spec/launch.feature CS-LNCH-247..254 (the shell's ssh-agent,
// launcher side). Agents are fake unix sockets under a short fixed root in
// /tmp (a socket path is at most 107 bytes); no real agent is ever dialled
// and no key material exists anywhere.

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kmacmcfarlane/claude-sandbox/internal/cascade"
	"github.com/kmacmcfarlane/claude-sandbox/internal/launch"
)

// fakeAgent listens at path and answers every connection's first 5 bytes
// with a 5-byte header of type reply (12 = identities answer; 0 = never
// answer). It returns how many requests it read.
func fakeAgent(path string, reply byte) *atomic.Int32 {
	l, err := net.Listen("unix", path)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(l.Close)
	n := new(atomic.Int32)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var req [5]byte
				if _, err := c.Read(req[:]); err != nil {
					return
				}
				n.Add(1)
				if reply == 0 {
					time.Sleep(3 * time.Second)
					return
				}
				// A large length field: the probe must not read or allocate it.
				c.Write([]byte{0x7f, 0xff, 0xff, 0xff, reply})
			}(c)
		}
	}()
	return n
}

var _ = Describe("the ssh-agent forward (launcher side)", func() {
	var (
		base, proj, home string
		env              map[string]string
		out, errw        *bytes.Buffer
	)
	t, f := true, false
	str := func(s string) *string { return &s }

	BeforeEach(func() {
		d, err := os.MkdirTemp("/tmp", "sag")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(os.RemoveAll, d)
		base = d
		proj, home = filepath.Join(base, "proj"), filepath.Join(base, "home")
		mkdir(proj)
		mkdir(home)
		env = map[string]string{}
		out, errw = &bytes.Buffer{}, &bytes.Buffer{}
	})
	get := func(k string) string { return env[k] }
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }

	check := func(c launch.SSHAgentChoice, files ...cascade.EnvFile) launch.SSHAgentState {
		return launch.CheckSSHAgent(c, launch.SSHAgentCheck{LookupEnv: lookup, Env: files, GOOS: "linux", Err: errw})
	}
	want := launch.SSHAgentChoice{Want: true, Source: launch.SSHAgentDefault}

	inputs := func() launch.Inputs {
		sh, err := os.MkdirTemp(base, "claude-sandbox")
		Expect(err).NotTo(HaveOccurred())
		return launch.Inputs{
			ProjectDir: proj, Home: home, HostUID: 1000, HostGID: 1000, HostUser: "t",
			Getenv: get, TempDir: sh,
			Instance: "otter", ImageName: "img", Cfg: &cascade.Config{},
			Out: out, Err: errw, GOOS: "linux",
		}
	}
	build := func(in launch.Inputs) (*launch.Plan, []string) {
		p, err := launch.Build(in)
		Expect(err).NotTo(HaveOccurred())
		return p, p.CreateArgs(proj)
	}
	label := func(args []string, key string) string {
		for _, l := range argPairs(args, "--label") {
			if v, ok := strings.CutPrefix(l, key+"="); ok {
				return v
			}
		}
		return "<absent>"
	}
	agents := 0
	agentAt := func() (string, *atomic.Int32) {
		agents++
		sock := filepath.Join(base, "agent"+strconv.Itoa(agents)+".sock")
		return sock, fakeAgent(sock, 12)
	}

	Describe("CS-LNCH-247: resolution", func() {
		resolve := func(cli *bool, cfg *cascade.Config, sshOn, headless, ralph bool) launch.SSHAgentChoice {
			c, err := launch.ResolveSSHAgent(cli, get, cfg, "/x/config.yaml", sshOn, headless, ralph)
			Expect(err).NotTo(HaveOccurred())
			return c
		}
		agentCfg := func(v string) *cascade.Config {
			c := &cascade.Config{}
			c.HostAccess.SSH.Agent = str(v)
			return c
		}

		It("CS-LNCH-247: the default follows ssh access for a terminal launch; headless and ralph have none", func() {
			Expect(resolve(nil, &cascade.Config{}, true, false, false)).To(Equal(launch.SSHAgentChoice{Want: true, Source: "default"}))
			Expect(resolve(nil, &cascade.Config{}, false, false, false)).To(Equal(launch.SSHAgentChoice{Want: false, Source: "default"}))
			Expect(resolve(nil, nil, true, true, false).Want).To(BeFalse(), "headless: unset is off")
			Expect(resolve(nil, nil, true, false, true)).To(Equal(launch.SSHAgentChoice{Want: false, Source: "forced"}), "ralph")
		})

		It("CS-LNCH-247: flag > env > key, a falsy env overriding the key; forward without ssh is agent-only", func() {
			Expect(resolve(nil, agentCfg("forward"), false, false, false)).To(Equal(launch.SSHAgentChoice{Want: true, Source: "config"}))
			Expect(resolve(nil, agentCfg("off"), true, false, false)).To(Equal(launch.SSHAgentChoice{Want: false, Source: "config"}))
			for _, v := range []string{"0", "false", "no", "OFF"} {
				env[launch.SSHAgentEnv] = v
				Expect(resolve(nil, agentCfg("forward"), true, false, false)).To(Equal(launch.SSHAgentChoice{Want: false, Source: "env"}), v)
			}
			for _, v := range []string{"1", "true", "yes", "Forward"} {
				env[launch.SSHAgentEnv] = v
				Expect(resolve(nil, agentCfg("off"), false, true, false)).To(Equal(launch.SSHAgentChoice{Want: true, Source: "env"}), v)
			}
			Expect(resolve(&f, agentCfg("forward"), true, false, false)).To(Equal(launch.SSHAgentChoice{Want: false, Source: "flag"}))
			env[launch.SSHAgentEnv] = "0"
			Expect(resolve(&t, nil, false, false, false)).To(Equal(launch.SSHAgentChoice{Want: true, Source: "flag"}))
			Expect(resolve(&t, nil, false, false, true)).To(Equal(launch.SSHAgentChoice{Want: false, Source: "forced"}), "ralph never, even on the flag")
			env[launch.SSHAgentEnv] = ""
			Expect(resolve(nil, nil, true, false, false).Source).To(Equal("default"), "empty is unset")
		})

		It("CS-LNCH-247: a bad value exits naming the variable or the file", func() {
			env[launch.SSHAgentEnv] = "maybe"
			_, err := launch.ResolveSSHAgent(nil, get, nil, "", true, false, false)
			Expect(err).To(MatchError(ContainSubstring(`CLAUDE_SANDBOX_SSH_AGENT="maybe"`)))
			delete(env, launch.SSHAgentEnv)
			_, err = launch.ResolveSSHAgent(&t, get, agentCfg("filtered"), "/x/config.yaml", true, false, true)
			Expect(err).To(MatchError(ContainSubstring(`hostAccess.ssh.agent: "filtered" in /x/config.yaml`)))
		})

		It("CS-LNCH-247: the key reads from YAML (off, forward, false) and is not in the merged JSON", func() {
			for raw, wantFwd := range map[string]bool{"off": false, "forward": true, "false": false, "yes": true} {
				cfg, err := cascade.LoadSnapshot([]cascade.ConfigFile{{Path: "/x/config.yaml", Content: []byte("hostAccess:\n  ssh:\n    agent: " + raw + "\n")}})
				Expect(err).NotTo(HaveOccurred(), raw)
				Expect(cfg.HostAccess.SSH.Agent).NotTo(BeNil(), raw)
				Expect(resolve(nil, cfg, !wantFwd, false, false).Want).To(Equal(wantFwd), raw)
				js, _ := json.Marshal(cfg)
				Expect(string(js)).NotTo(ContainSubstring("Agent"), raw)
			}
		})
	})

	Describe("CS-LNCH-248: the early check", func() {
		It("CS-LNCH-248: off checks nothing", func() {
			st := check(launch.SSHAgentChoice{Source: "flag"})
			Expect(st.Outcome).To(Equal(launch.SSHAgentOff))
			Expect(errw.String()).To(BeEmpty())
		})

		It("CS-LNCH-248: an assigning env-file line stands the launcher aside; Build says so, naming mounts: when no bind covers it", func() {
			sock, n := agentAt()
			env["SSH_AUTH_SOCK"] = sock
			ef := cascade.EnvFile{Path: "/p/.claude-sandbox/env", Content: []byte("SSH_AUTH_SOCK=/agents/a.sock\n")}
			st := check(want, ef)
			Expect(st.Outcome).To(Equal(launch.SSHAgentEnvFile))
			Expect(st.EnvFile).To(Equal("/p/.claude-sandbox/env"))
			Expect(n.Load()).To(Equal(int32(0)), "no probe")
			in := inputs()
			in.SSHAgent = st
			in.Env = []cascade.EnvFile{ef}
			p, args := build(in)
			Expect(p.SSHAgentSource).To(BeEmpty())
			Expect(strings.Join(args, " ")).NotTo(ContainSubstring("ssh-agent.sock"))
			Expect(argPairs(args, "-e")).NotTo(ContainElement(HavePrefix("SSH_AUTH_SOCK=")))
			Expect(label(args, launch.LabelSSHAgent)).To(Equal("envfile:default"))
			Expect(out.String()).To(ContainSubstring("SSH agent: not forwarded, because /p/.claude-sandbox/env sets SSH_AUTH_SOCK. The container cannot reach /agents/a.sock; mount it with a mounts: entry."))

			// With a bind covering the value, the line stops at the reason.
			out.Reset()
			in = inputs()
			in.SSHAgent, in.Env = st, []cascade.EnvFile{ef}
			in.Cfg = &cascade.Config{Mounts: []cascade.Mount{{Host: "/agents", Container: "/agents"}}}
			build(in)
			Expect(out.String()).To(ContainSubstring("sets SSH_AUTH_SOCK."))
			Expect(out.String()).NotTo(ContainSubstring("cannot reach"))
		})

		It("CS-LNCH-248: a bare env-file line is the shell source: probed and bound, the -e replacing it", func() {
			sock, n := agentAt()
			env["SSH_AUTH_SOCK"] = sock
			st := check(want, cascade.EnvFile{Path: "/p/env", Content: []byte("SSH_AUTH_SOCK\n")})
			Expect(st.Outcome).To(BeEmpty())
			Expect(st.Resolved).To(Equal(sock))
			Expect(n.Load()).To(Equal(int32(1)))
		})

		It("CS-LNCH-248: a symlink resolves to the socket; one identities request, the body never read", func() {
			sock, n := agentAt()
			link := filepath.Join(base, "ssh_auth_sock")
			Expect(os.Symlink(sock, link)).To(Succeed())
			env["SSH_AUTH_SOCK"] = link + "/"
			st := check(want)
			Expect(st.Outcome).To(BeEmpty())
			Expect(st.Lexical).To(Equal(link))
			Expect(st.Resolved).To(Equal(sock))
			Expect(n.Load()).To(Equal(int32(1)))
			Expect(errw.String()).To(BeEmpty())
		})

		DescribeTable("CS-LNCH-248: every failure is one WARNING naming the off switch; outcome stooddown",
			func(setup func() string, why string) {
				env["SSH_AUTH_SOCK"] = setup()
				st := check(want)
				Expect(st.Outcome).To(Equal(launch.SSHAgentStoodDown))
				Expect(strings.Count(errw.String(), "\n")).To(Equal(1), errw.String())
				Expect(errw.String()).To(HavePrefix("WARNING: SSH agent not forwarded: "))
				Expect(errw.String()).To(ContainSubstring(why))
				Expect(errw.String()).To(ContainSubstring("hostAccess.ssh.agent: off, --no-ssh-agent or CLAUDE_SANDBOX_SSH_AGENT=0"))
			},
			Entry("relative", func() string { return "agent.sock" }, "not an absolute path"),
			Entry("dangling", func() string { return filepath.Join(base, "gone") }, "no such file"),
			Entry("not a socket", func() string { p := filepath.Join(base, "file"); touch(p, ""); return p }, "is not a socket"),
			Entry("a comma", func() string {
				p := filepath.Join(base, "a,b.sock")
				fakeAgent(p, 12)
				return p
			}, "a comma"),
			Entry("not an agent", func() string {
				p := filepath.Join(base, "other.sock")
				fakeAgent(p, 5)
				return p
			}, "did not answer (not an ssh-agent answer)"),
			Entry("nobody listening", func() string {
				p := filepath.Join(base, "dead.sock")
				l, err := net.Listen("unix", p)
				Expect(err).NotTo(HaveOccurred())
				l.(*net.UnixListener).SetUnlinkOnClose(false)
				l.Close()
				return p
			}, "did not answer"),
		)

		It("CS-LNCH-248: unset or empty under the default is silent; asked for, one WARNING", func() {
			for _, v := range []string{"", "-"} {
				if v == "-" {
					env["SSH_AUTH_SOCK"] = ""
				}
				st := check(want)
				Expect(st.Outcome).To(Equal(launch.SSHAgentStoodDown))
				Expect(errw.String()).To(BeEmpty())
			}
			for _, src := range []string{"flag", "env", "config"} {
				errw.Reset()
				st := check(launch.SSHAgentChoice{Want: true, Source: src})
				Expect(st.Outcome).To(Equal(launch.SSHAgentStoodDown), src)
				Expect(strings.Count(errw.String(), "\n")).To(Equal(1), src)
				Expect(errw.String()).To(ContainSubstring("WARNING: SSH agent not forwarded: SSH_AUTH_SOCK is not set"), src)
			}
		})

		It("CS-LNCH-248: a double quote is refused, the nested evidence too", func() {
			p := filepath.Join(base, `q"a.sock`)
			fakeAgent(p, 12)
			env["SSH_AUTH_SOCK"] = p
			Expect(check(want).Outcome).To(Equal(launch.SSHAgentStoodDown))
			Expect(errw.String()).To(ContainSubstring("a double quote"))
			errw.Reset()
			env["CLAUDE_SANDBOX_PROJECT_DIR"] = "/outer"
			env["SSH_AUTH_SOCK"] = launch.SSHAgentTarget
			env[launch.SSHAgentSourceEnv] = `/run/user/1000/a"b`
			Expect(check(want).Outcome).To(Equal(launch.SSHAgentStoodDown))
		})

		It("CS-LNCH-248: an empty env-file value gets no cannot-reach clause", func() {
			ef := cascade.EnvFile{Path: "/p/env", Content: []byte("SSH_AUTH_SOCK=\n")}
			st := check(want, ef)
			Expect(st.Outcome).To(Equal(launch.SSHAgentEnvFile))
			in := inputs()
			in.SSHAgent, in.Env = st, []cascade.EnvFile{ef}
			build(in)
			Expect(out.String()).To(ContainSubstring("SSH agent: not forwarded, because /p/env sets SSH_AUTH_SOCK."))
			Expect(out.String()).NotTo(ContainSubstring("cannot reach"))
		})

		It("CS-LNCH-248: a socket owned by someone else stands down", func() {
			sock, _ := agentAt()
			env["SSH_AUTH_SOCK"] = sock
			st := launch.CheckSSHAgent(want, launch.SSHAgentCheck{LookupEnv: lookup, GOOS: "linux", Err: errw,
				Getuid: func() int { return os.Getuid() + 1 }})
			Expect(st.Outcome).To(Equal(launch.SSHAgentStoodDown))
			Expect(errw.String()).To(ContainSubstring("is not owned by you"))
		})

		It("CS-LNCH-248: an agent that never answers is cut at the budget", func() {
			sock := filepath.Join(base, "slow.sock")
			fakeAgent(sock, 0)
			env["SSH_AUTH_SOCK"] = sock
			start := time.Now()
			st := launch.CheckSSHAgent(want, launch.SSHAgentCheck{LookupEnv: lookup, GOOS: "linux", Err: errw, Budget: 200 * time.Millisecond})
			Expect(time.Since(start)).To(BeNumerically("<", 2*time.Second))
			Expect(st.Outcome).To(Equal(launch.SSHAgentStoodDown))
			Expect(errw.String()).To(ContainSubstring("did not answer"))
		})
	})

	Describe("CS-LNCH-249..252: Build", func() {
		forwarded := func() (launch.Inputs, string) {
			sock, _ := agentAt()
			env["SSH_AUTH_SOCK"] = sock
			st := check(want)
			Expect(st.Outcome).To(BeEmpty(), errw.String())
			in := inputs()
			in.SSHAgent = st
			return in, sock
		}

		It("CS-LNCH-250: forward binds the socket file with --mount at the fixed path, never -v", func() {
			in, sock := forwarded()
			in.SSHAgent.Source = "flag"
			p, args := build(in)
			Expect(p.SSHAgentSource).To(Equal(sock))
			Expect(argPairs(args, "--mount")).To(ContainElement("type=bind,source=" + sock + ",target=/run/claude-sandbox/ssh-agent.sock"))
			Expect(argPairs(args, "-v")).NotTo(ContainElement(ContainSubstring(sock)))
			Expect(argPairs(args, "-v")).NotTo(ContainElement(HavePrefix(base + ":")))
			Expect(argPairs(args, "-e")).To(ContainElement("SSH_AUTH_SOCK=/run/claude-sandbox/ssh-agent.sock"))
			Expect(argPairs(args, "-e")).To(ContainElement("CLAUDE_SANDBOX_SSH_AGENT_SOURCE=" + sock))
			Expect(label(args, launch.LabelSSHAgent)).To(Equal("forward:flag"))
			Expect(label(args, launch.LabelAccess)).To(Equal("ssh-agent=flag"))
			Expect(launch.ParseAccess(label(args, launch.LabelAccess))).To(HaveKeyWithValue("ssh-agent", "flag"))
			Expect(out.String()).To(ContainSubstring("SSH agent: forwarded (" + sock + "); sessions can sign as you with every key it holds"))
			Expect(out.String()).To(ContainSubstring("no key files and no ssh config are visible"))
			Expect(out.String()).NotTo(ContainSubstring("ForwardAgent"))
			Expect(out.String()).To(ContainSubstring("Off: hostAccess.ssh.agent: off, --no-ssh-agent or CLAUDE_SANDBOX_SSH_AGENT=0."))
		})

		It("CS-LNCH-250: with ~/.ssh mounted the banner names ForwardAgent", func() {
			in, _ := forwarded()
			mkdir(filepath.Join(home, ".ssh"))
			in.CLISSH = &t
			_, args := build(in)
			Expect(label(args, launch.LabelAccess)).To(Equal("ssh=flag,ssh-agent=default"))
			Expect(out.String()).To(ContainSubstring("pass it on to the hosts your ~/.ssh/config gives ForwardAgent"))
		})

		It("CS-LNCH-249: a source under a read-write -v stands down; a read-only one (~/.ssh) does not count", func() {
			sshDir := filepath.Join(home, ".ssh")
			mkdir(sshDir)
			sock := filepath.Join(sshDir, "agent.sock")
			fakeAgent(sock, 12)
			env["SSH_AUTH_SOCK"] = sock
			in := inputs()
			in.SSHAgent = check(want)
			in.CLISSH = &t
			p, _ := build(in)
			Expect(p.SSHAgentSource).To(Equal(sock), "under the :ro ~/.ssh: bound")

			errw.Reset()
			psock := filepath.Join(proj, "a.sock")
			fakeAgent(psock, 12)
			env["SSH_AUTH_SOCK"] = psock
			in = inputs()
			in.SSHAgent = check(want)
			p, args := build(in)
			Expect(p.SSHAgentSource).To(BeEmpty())
			Expect(argPairs(args, "--mount")).To(BeEmpty())
			Expect(argPairs(args, "-e")).To(ContainElement("CLAUDE_SANDBOX_SSH_AGENT_SOURCE="))
			Expect(argPairs(args, "-e")).NotTo(ContainElement(HavePrefix("SSH_AUTH_SOCK=")))
			Expect(label(args, launch.LabelSSHAgent)).To(Equal("stooddown:default"))
			Expect(errw.String()).To(ContainSubstring("WARNING: SSH agent not forwarded: " + psock + " lies under the read-write mount " + proj + ":" + proj))
		})

		It("CS-LNCH-249: the resolved form counts too", func() {
			psock := filepath.Join(proj, "a.sock")
			fakeAgent(psock, 12)
			link := filepath.Join(base, "link.sock")
			Expect(os.Symlink(psock, link)).To(Succeed())
			env["SSH_AUTH_SOCK"] = link
			in := inputs()
			in.SSHAgent = check(want)
			p, _ := build(in)
			Expect(p.SSHAgentSource).To(BeEmpty())
			Expect(errw.String()).To(ContainSubstring(psock + " lies under the read-write mount"))
		})

		It("CS-LNCH-251: a cascade mount at, above or below the target stands down", func() {
			for _, c := range []string{"/run/claude-sandbox/ssh-agent.sock", "/run", "/run/claude-sandbox/ssh-agent.sock/x"} {
				errw.Reset()
				in, _ := forwarded()
				in.Cfg = &cascade.Config{Mounts: []cascade.Mount{{Host: "/srv/x", Container: c}}}
				p, args := build(in)
				Expect(p.SSHAgentSource).To(BeEmpty(), c)
				Expect(label(args, launch.LabelSSHAgent)).To(Equal("stooddown:default"), c)
				Expect(errw.String()).To(ContainSubstring("a cascade mount covers /run/claude-sandbox/ssh-agent.sock"), c)
			}
		})

		It("CS-LNCH-251: darwin stands down with one line naming Docker Desktop's socket", func() {
			sock, n := agentAt()
			env["SSH_AUTH_SOCK"] = sock
			st := launch.CheckSSHAgent(want, launch.SSHAgentCheck{LookupEnv: lookup, GOOS: "darwin", Err: errw})
			Expect(st.Outcome).To(Equal(launch.SSHAgentStoodDown))
			Expect(n.Load()).To(Equal(int32(0)))
			Expect(strings.Count(errw.String(), "\n")).To(Equal(1))
			Expect(errw.String()).To(ContainSubstring("/run/host-services/ssh-auth.sock"))
			Expect(errw.String()).To(ContainSubstring("mounts: entry"))
		})

		It("CS-LNCH-251: the create error names a missing bind source", func() {
			ce := &launch.CreateError{Stderr: "Error response from daemon: invalid mount config for type \"bind\": bind source path does not exist: /tmp/x/agent.sock"}
			Expect(ce.BindSourceMissing("/tmp/x/agent.sock")).To(BeTrue())
			Expect(ce.BindSourceMissing("/tmp/y")).To(BeFalse())
			Expect(ce.BindSourceMissing("")).To(BeFalse())
		})

		It("CS-LNCH-252: the evidence is forced on every create, empty when not bound; an env file defining it warns", func() {
			in := inputs()
			_, args := build(in)
			Expect(argPairs(args, "-e")).To(ContainElement("CLAUDE_SANDBOX_SSH_AGENT_SOURCE="))
			Expect(label(args, launch.LabelSSHAgent)).To(Equal("off:default"))
			Expect(errw.String()).To(BeEmpty())

			in = inputs()
			in.Env = []cascade.EnvFile{{Path: "/p/env", Content: []byte("CLAUDE_SANDBOX_SSH_AGENT_SOURCE=/x\n")}}
			_, args = build(in)
			Expect(argPairs(args, "-e")).To(ContainElement("CLAUDE_SANDBOX_SSH_AGENT_SOURCE="))
			Expect(errw.String()).To(ContainSubstring("WARNING: an env file defines CLAUDE_SANDBOX_SSH_AGENT_SOURCE"))
		})

		It("CS-LNCH-252: nested, the evidence is bound without a probe only with the fixed SSH_AUTH_SOCK", func() {
			env["CLAUDE_SANDBOX_PROJECT_DIR"] = "/outer"
			env["SSH_AUTH_SOCK"] = launch.SSHAgentTarget
			env[launch.SSHAgentSourceEnv] = "/run/user/1000/gcr/ssh"
			st := check(want)
			Expect(st.Outcome).To(BeEmpty())
			Expect(st.Resolved).To(Equal("/run/user/1000/gcr/ssh"))
			Expect(errw.String()).To(BeEmpty())

			env[launch.SSHAgentSourceEnv] = ""
			st = check(want)
			Expect(st.Outcome).To(Equal(launch.SSHAgentStoodDown))
			Expect(errw.String()).To(HavePrefix("Note: SSH agent not forwarded: this launcher runs inside a sandbox"))

			errw.Reset()
			env[launch.SSHAgentSourceEnv] = "/run/user/1000/gcr/ssh"
			env["SSH_AUTH_SOCK"] = "/tmp/ssh-x/agent.1"
			Expect(check(want).Outcome).To(Equal(launch.SSHAgentStoodDown))
			Expect(errw.String()).To(HavePrefix("Note: "))
		})

		It("CS-LNCH-253: ralph forwards nothing and adds no hash line", func() {
			var texts []string
			DeferCleanup(launch.CaptureFingerprintText(func(s string) { texts = append(texts, s) }))
			in, _ := forwarded()
			in.RalphMode = true
			in.SSHAgent.SSHAgentChoice = launch.SSHAgentChoice{Want: false, Source: launch.SSHAgentForced} // ResolveSSHAgent's answer for ralph
			in.SSHAgent.Outcome = launch.SSHAgentOff
			p, args := build(in)
			Expect(p.SSHAgentSource).To(BeEmpty())
			Expect(label(args, launch.LabelSSHAgent)).To(Equal("off:forced"))
			Expect(argPairs(args, "--mount")).To(BeEmpty())
			Expect(strings.Join(texts, "")).NotTo(ContainSubstring("sshAgent"))
		})

		It("CS-LNCH-254: the hash gains sshAgent=forward when wanted, whatever applied; never the path", func() {
			var texts []string
			DeferCleanup(launch.CaptureFingerprintText(func(s string) { texts = append(texts, s) }))
			in, sock := forwarded()
			bound, _ := build(in)
			Expect(texts[len(texts)-1]).To(ContainSubstring("sshAgent=forward\n"))
			Expect(texts[len(texts)-1]).NotTo(ContainSubstring(sock))

			in2 := inputs()
			in2.SSHAgent = launch.SSHAgentState{SSHAgentChoice: want, Outcome: launch.SSHAgentStoodDown}
			stood, _ := build(in2)
			Expect(stood.ConfigHash).To(Equal(bound.ConfigHash), "stood down hashes like applied")

			off, _ := build(inputs())
			Expect(texts[len(texts)-1]).NotTo(ContainSubstring("sshAgent"))
			Expect(off.ConfigHash).NotTo(Equal(bound.ConfigHash))
		})

		It("CS-LNCH-254: the label parses back; unknown values do not", func() {
			o, s, ok := launch.ParseSSHAgentLabel("off:env")
			Expect([]any{o, s, ok}).To(Equal([]any{"off", "env", true}))
			_, _, ok = launch.ParseSSHAgentLabel("off:forced")
			Expect(ok).To(BeTrue())
			for _, bad := range []string{"", "forward", "maybe:flag", "forward:shell"} {
				_, _, ok := launch.ParseSSHAgentLabel(bad)
				Expect(ok).To(BeFalse(), bad)
			}
		})
	})
})
