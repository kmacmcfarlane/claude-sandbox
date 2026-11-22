package main

// Spec: spec/launch.feature CS-LNCH-247..255 (the shell's ssh-agent through
// the CLI). The agent is a fake unix socket under a short /tmp root that
// answers an identities request with a bare header: no real agent is ever
// dialled and no key material exists.

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kmacmcfarlane/claude-sandbox/internal/cascade"
	"github.com/kmacmcfarlane/claude-sandbox/internal/execx"
	"github.com/kmacmcfarlane/claude-sandbox/internal/launch"
	"github.com/kmacmcfarlane/claude-sandbox/internal/registry"
	"github.com/kmacmcfarlane/claude-sandbox/internal/sessionend"
	"github.com/kmacmcfarlane/claude-sandbox/internal/sessions"
	"github.com/kmacmcfarlane/claude-sandbox/internal/sessions/sessionstest"
	"github.com/kmacmcfarlane/claude-sandbox/internal/tmuxpane"
)

// fakeAgentCLI serves a type-12 header to every request at a fresh socket.
func fakeAgentCLI() string {
	d, err := os.MkdirTemp("/tmp", "sagc")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(os.RemoveAll, d)
	sock := filepath.Join(d, "agent.sock")
	l, err := net.Listen("unix", sock)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(l.Close)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var req [5]byte
				if _, err := c.Read(req[:]); err == nil {
					c.Write([]byte{0, 0, 0, 5, 12})
				}
			}(c)
		}
	}()
	return sock
}

var _ = Describe("the ssh-agent forward (CLI, CS-LNCH-247..255)", func() {
	var f *cliFixture
	BeforeEach(func() { f = newCLIFixture() })

	mountOf := func(args []string) []string {
		var out []string
		for _, m := range argPairsCLI(args, "--mount") {
			if strings.Contains(m, launch.SSHAgentTarget) {
				out = append(out, m)
			}
		}
		return out
	}
	builds := func() int {
		n := 0
		for _, c := range f.fake.Calls {
			if c.Name == "docker" && len(c.Args) > 0 && (c.Args[0] == "build" || c.Args[0] == "buildx") {
				n++
			}
		}
		return n
	}

	It("CS-LNCH-247, CS-LNCH-250: --ssh forwards the shell's agent by default, with one banner", func() {
		sock := fakeAgentCLI()
		f.envmap["SSH_AUTH_SOCK"] = sock
		Expect(os.MkdirAll(filepath.Join(f.home, ".ssh"), 0o700)).To(Succeed())
		Expect(f.run("--ssh", "--new")).To(Equal(0), f.errw.String())
		args := f.launched().Args
		Expect(mountOf(args)).To(Equal([]string{"type=bind,source=" + sock + ",target=" + launch.SSHAgentTarget}))
		Expect(argPairsCLI(args, "-e")).To(ContainElement("SSH_AUTH_SOCK=" + launch.SSHAgentTarget))
		l := labelsOf(args)
		Expect(l[launch.LabelSSHAgent]).To(Equal("forward:default"))
		Expect(l[launch.LabelAccess]).To(Equal("ssh=flag,ssh-agent=default"))
		Expect(strings.Count(f.out.String(), "SSH agent: forwarded")).To(Equal(1))
		Expect(f.out.String()).To(ContainSubstring("ForwardAgent"))
	})

	It("CS-LNCH-247: --no-ssh-agent, the env off and the key off each turn it off; nothing is dialled", func() {
		f.envmap["SSH_AUTH_SOCK"] = filepath.Join(f.tmp, "never-dialled")
		Expect(f.run("--ssh", "--no-ssh-agent", "--new")).To(Equal(0), f.errw.String())
		args := f.launched().Args
		Expect(mountOf(args)).To(BeEmpty())
		Expect(labelsOf(args)[launch.LabelSSHAgent]).To(Equal("off:flag"))
		Expect(f.errw.String()).NotTo(ContainSubstring("SSH agent"))

		g := newCLIFixture()
		g.envmap["CLAUDE_SANDBOX_SSH_AGENT"] = "0"
		Expect(g.run("--ssh", "--new")).To(Equal(0), g.errw.String())
		Expect(labelsOf(g.launched().Args)[launch.LabelSSHAgent]).To(Equal("off:env"))

		h := newCLIFixture()
		writeFile(filepath.Join(h.proj, ".claude-sandbox", "config.yaml"), "hostAccess:\n  ssh:\n    enabled: true\n    agent: off\n")
		Expect(h.run("--new")).To(Equal(0), h.errw.String())
		Expect(labelsOf(h.launched().Args)[launch.LabelSSHAgent]).To(Equal("off:config"))
	})

	It("CS-LNCH-247: agent-only: --ssh-agent without --ssh forwards and mounts no ~/.ssh", func() {
		f.envmap["SSH_AUTH_SOCK"] = fakeAgentCLI()
		Expect(os.MkdirAll(filepath.Join(f.home, ".ssh"), 0o700)).To(Succeed())
		Expect(f.run("--ssh-agent", "--new")).To(Equal(0), f.errw.String())
		args := f.launched().Args
		Expect(mountOf(args)).To(HaveLen(1))
		Expect(argPairsCLI(args, "-v")).NotTo(ContainElement(HavePrefix(filepath.Join(f.home, ".ssh"))))
		Expect(f.out.String()).To(ContainSubstring("no key files and no ssh config are visible"))
	})

	It("CS-LNCH-247: a bad value exits 2 before any image work, naming the file", func() {
		cfg := filepath.Join(f.proj, ".claude-sandbox", "config.yaml")
		writeFile(cfg, "hostAccess:\n  ssh:\n    agent: sometimes\n")
		Expect(f.run("--new")).To(Equal(2))
		Expect(f.errw.String()).To(ContainSubstring(`hostAccess.ssh.agent: "sometimes" in ` + cfg))
		Expect(builds()).To(Equal(0))
		for _, c := range f.fake.Calls {
			Expect(c.Args).NotTo(ContainElement("create"))
		}
	})

	It("CS-LNCH-248: with ssh on and no SSH_AUTH_SOCK the default prints nothing; asked for, one WARNING", func() {
		Expect(f.run("--ssh", "--new")).To(Equal(0), f.errw.String())
		Expect(f.errw.String()).NotTo(ContainSubstring("SSH agent"))
		Expect(f.out.String()).NotTo(ContainSubstring("SSH agent"))
		Expect(labelsOf(f.launched().Args)[launch.LabelSSHAgent]).To(Equal("stooddown:default"))

		g := newCLIFixture()
		Expect(g.run("--ssh-agent", "--new")).To(Equal(0), g.errw.String())
		Expect(strings.Count(g.errw.String(), "WARNING: SSH agent not forwarded: SSH_AUTH_SOCK is not set")).To(Equal(1))
		Expect(labelsOf(g.launched().Args)[launch.LabelSSHAgent]).To(Equal("stooddown:flag"))
	})

	It("CS-LNCH-251: a create refused for a missing bind source is retried once without the agent; the hash is unchanged", func() {
		sock := fakeAgentCLI()
		f.envmap["SSH_AUTH_SOCK"] = sock
		calls := 0
		var creates [][]string
		f.fake.OnFunc("docker create", func(c execx.Cmd) (string, error) {
			calls++
			creates = append(creates, c.Args)
			if calls == 1 {
				c.Stderr.Write([]byte("Error response from daemon: invalid mount config for type \"bind\": bind source path does not exist: " + sock + "\n"))
				return "", execx.Fail(125)
			}
			return "abc123\n", nil
		})
		Expect(f.run("--ssh", "--new")).To(Equal(0), f.errw.String())
		Expect(calls).To(Equal(2))
		first, second := labelsOf(creates[0]), labelsOf(creates[1])
		Expect(mountOf(creates[0])).To(HaveLen(1))
		Expect(mountOf(creates[1])).To(BeEmpty())
		Expect(argPairsCLI(creates[1], "-e")).NotTo(ContainElement(HavePrefix("SSH_AUTH_SOCK=")))
		Expect(argPairsCLI(creates[1], "-e")).To(ContainElement(launch.SSHAgentSourceEnv + "="))
		Expect(second[launch.LabelSSHAgent]).To(Equal("stooddown:default"))
		Expect(second[launch.LabelAccess]).To(Equal("ssh=flag"))
		Expect(second["claude-sandbox.confighash"]).To(Equal(first["claude-sandbox.confighash"]))
		Expect(strings.Count(f.errw.String(), "WARNING: SSH agent not forwarded: the Docker daemon cannot see "+sock)).To(Equal(1))
		Expect(f.errw.String()).To(ContainSubstring("hostAccess.ssh.agent: off"))
	})

	It("CS-LNCH-253: headless forwards only on an explicit forward, every line on stderr", func() {
		sock := fakeAgentCLI()
		f.envmap["SSH_AUTH_SOCK"] = sock
		Expect(f.run("headless", "--ssh", "--")).To(Equal(0), f.errw.String())
		Expect(mountOf(f.launched().Args)).To(BeEmpty())
		Expect(f.errw.String()).NotTo(ContainSubstring("SSH agent"))

		g := newCLIFixture()
		g.envmap["SSH_AUTH_SOCK"] = sock
		g.envmap["CLAUDE_SANDBOX_SSH_AGENT"] = "forward"
		Expect(g.run("headless", "--")).To(Equal(0), g.errw.String())
		Expect(mountOf(g.launched().Args)).To(HaveLen(1))
		Expect(g.errw.String()).To(ContainSubstring("SSH agent: forwarded"))
		Expect(g.out.String()).NotTo(ContainSubstring("SSH agent"))
	})

	It("CS-LNCH-253: ralph never forwards, whatever the key", func() {
		f.envmap["SSH_AUTH_SOCK"] = fakeAgentCLI()
		f.envmap["CLAUDE_SANDBOX_SSH_AGENT"] = "forward"
		in, err := launch.ResolveSSHAgent(nil, f.env.Getenv, nil, "", true, false, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(in.Want).To(BeFalse())
	})

	It("CS-LNCH-254: an attach to a stood-down container while forward is wanted prints one Note with --restart", func() {
		f.envmap["CLAUDE_SANDBOX_HOST_ACCESS_SSH_ENABLED"] = "1"
		row := func(label string) string {
			base := sessionstest.Set(nil, map[int]string{
				sessionstest.Name: "cs-a", sessionstest.Status: "Up 1 hour", sessionstest.Project: f.proj,
				sessionstest.Mode: "claude", sessionstest.Instance: "otter", sessionstest.Version: "v1",
				sessionstest.PIDClass: "3", sessionstest.State: "running",
				sessionstest.CreatedAt: "2026-09-30 12:00:00 +0000 UTC", sessionstest.SSHAgent: label,
			})
			return sessionstest.Row(base...)
		}
		var cur string
		f.fake.On("docker top", "PID  COMMAND\n1  claude\n", nil)
		f.fake.OnFunc("docker ps", func(execx.Cmd) (string, error) { return cur + "\n", nil })
		cur = row("stooddown:default")
		// No agent in this shell: a restart could not forward either.
		Expect(f.run("--attach=otter", "--allow-config-drift")).To(Equal(0), f.errw.String())
		Expect(f.errw.String()).NotTo(ContainSubstring("ssh-agent forward"))
		f.envmap["SSH_AUTH_SOCK"] = "/run/user/1000/gcr/ssh"
		f.env.GOOS = "darwin"
		f.errw.Reset()
		Expect(f.run("--attach=otter", "--allow-config-drift")).To(Equal(0), f.errw.String())
		Expect(f.errw.String()).NotTo(ContainSubstring("ssh-agent forward"), "darwin")
		f.env.GOOS = "linux"
		f.errw.Reset()
		Expect(f.run("--attach=otter", "--allow-config-drift")).To(Equal(0), f.errw.String())
		Expect(strings.Count(f.errw.String(), "Note: 'otter' started without the ssh-agent forward")).To(Equal(1))
		Expect(f.errw.String()).To(ContainSubstring("claude-sandbox --restart=otter"))

		for _, l := range []string{"forward:default", "off:flag", ""} {
			f.errw.Reset()
			cur = row(l)
			Expect(f.run("--attach=otter", "--allow-config-drift")).To(Equal(0), f.errw.String())
			Expect(f.errw.String()).NotTo(ContainSubstring("ssh-agent forward"), l)
		}
		f.errw.Reset()
		cur = row("stooddown:default")
		f.envmap["CLAUDE_SANDBOX_SSH_AGENT"] = "0"
		Expect(f.run("--attach=otter", "--allow-config-drift")).To(Equal(0), f.errw.String())
		Expect(f.errw.String()).NotTo(ContainSubstring("ssh-agent forward"), "not wanted now")
	})

	It("CS-LNCH-254: the drift build hashes the wanted forward, never its socket", func() {
		on, off := true, false
		hash := func(lf *launchFlags) string {
			h, _ := wouldBeFingerprint(f.env, f.proj, lf, &cascade.Config{}, nil, nil, nil, nil, nil)
			Expect(h).NotTo(BeEmpty(), f.errw.String())
			return h
		}
		wanted := hash(&launchFlags{SSH: &on})
		Expect(hash(&launchFlags{SSH: &on, SSHAgent: &off})).NotTo(Equal(wanted))
		f.envmap["SSH_AUTH_SOCK"] = fakeAgentCLI()
		Expect(hash(&launchFlags{SSH: &on})).To(Equal(wanted), "the shell's socket is not hashed")
		Expect(hash(&launchFlags{SSHAgent: &on})).NotTo(Equal(hash(&launchFlags{})))
	})

	Describe("CS-LNCH-255: restart and the ways back", func() {
		It("CS-LNCH-255: the flag parses both ways and a restore replays an explicit off", func() {
			lf, err := scanLaunchArgs([]string{"--ssh-agent", "--new"})
			Expect(err).NotTo(HaveOccurred())
			Expect(*lf.SSHAgent).To(BeTrue())
			m := tmuxpane.Mark{Project: "/p", Conversation: "0b5e9c3a-1f2d-4e5f-8a9b-0c1d2e3f4a5b", SSHAgentOff: true}
			lf, err = scanLaunchArgs(tmuxpane.ResumeArgs(m))
			Expect(err).NotTo(HaveOccurred())
			Expect(lf.SSHAgent).NotTo(BeNil())
			Expect(*lf.SSHAgent).To(BeFalse())
		})

		It("CS-LNCH-255: --restart carries a flag or env choice by source, whatever the outcome; config and default re-resolve", func() {
			for label, want := range map[string]string{
				"forward:flag": "--ssh-agent", "stooddown:env": "--ssh-agent",
				"off:flag": "--no-ssh-agent", "off:env": "--no-ssh-agent",
				"forward:config": "", "off:default": "", "off:forced": "", "": "",
			} {
				lf := &launchFlags{}
				c, ok := carrySSHAgent(lf, sessions.Session{SSHAgent: label})
				if want == "" {
					Expect(ok).To(BeFalse(), label)
					Expect(lf.SSHAgent).To(BeNil(), label)
					continue
				}
				Expect(ok).To(BeTrue(), label)
				Expect(c.flag).To(Equal(want), label)
				Expect(*lf.SSHAgent).To(Equal(want == "--ssh-agent"), label)
			}
			own := false
			lf := &launchFlags{SSHAgent: &own}
			_, ok := carrySSHAgent(lf, sessions.Session{SSHAgent: "forward:flag"})
			Expect(ok).To(BeFalse(), "this launch's own flag wins")
		})

		It("CS-LNCH-255: the restart failure block's command carries the flag it carried", func() {
			rs := &restartState{mark: tmuxpane.Mark{Project: "/p", Conversation: "0b5e9c3a-1f2d-4e5f-8a9b-0c1d2e3f4a5b"}, carried: []string{"--no-ssh-agent"}}
			Expect(rs.resumeCmd()).To(ContainSubstring("claude-sandbox --no-ssh-agent --new"))
			Expect(rs.pickerCmd()).To(ContainSubstring("--no-ssh-agent"))
		})

		It("CS-LNCH-255: pane marks take sshAgentOff from an explicit off only", func() {
			plan := &launch.Plan{ContainerName: "c", ProjectDir: "/p", SSHAgent: "off:flag"}
			Expect(newContainerMark(plan, "", tmuxpane.LaunchRecord{}, time.Now(), "", "").next.SSHAgentOff).To(BeTrue())
			plan.SSHAgent = "off:default"
			Expect(newContainerMark(plan, "", tmuxpane.LaunchRecord{}, time.Now(), "", "").next.SSHAgentOff).To(BeFalse())
			s := sessions.Session{Name: "c", Project: "/p", RegistryDir: "/h/.claude/sessions", SSHAgent: "off:env"}
			Expect(attachMark(s, "/h", "").next.SSHAgentOff).To(BeTrue())
			s.SSHAgent = "off:config"
			Expect(attachMark(s, "/h", "").next.SSHAgentOff).To(BeFalse())
			s.SSHAgent = "off:forced" // ralph: never an explicit off
			Expect(attachMark(s, "/h", "").next.SSHAgentOff).To(BeFalse())
			s.SSHAgent = "off:flag"
			Expect(joinMark(s, "/h", worktreeChoice{}, tmuxpane.LaunchRecord{}, time.Now(), "").next.SSHAgentOff).To(BeTrue())
		})

		It("CS-LNCH-255: session-ends.jsonl's command carries --no-ssh-agent; an explicit forward is named in unreplayed", func() {
			m := tmuxpane.Mark{Project: "/p", SSHAgentOff: true}
			rec := registry.Record{SessionID: "0b5e9c3a-1f2d-4e5f-8a9b-0c1d2e3f4a5b", Cwd: "/p"}
			Expect(sessionend.ResumeCommandWith(m, rec, nil)).To(ContainSubstring("--no-ssh-agent"))
			on := true
			rec2 := launchRecord(f.env, &launchFlags{SSHAgent: &on})
			Expect(rec2.Unreplayed).To(ContainElement("--ssh-agent"))
			f.envmap["CLAUDE_SANDBOX_SSH_AGENT"] = "forward"
			Expect(launchRecord(f.env, &launchFlags{}).Unreplayed).To(ContainElement("CLAUDE_SANDBOX_SSH_AGENT"))
			f.envmap["CLAUDE_SANDBOX_SSH_AGENT"] = "0"
			Expect(launchRecord(f.env, &launchFlags{}).Unreplayed).NotTo(ContainElement("CLAUDE_SANDBOX_SSH_AGENT"), "an off is replayed, not named")
		})
	})
})
