package tmuxpane_test

// Spec: spec/launch.feature CS-LNCH-255 — an explicit ssh-agent off rides the
// pane mark (sshAgentOff) and every printed way back replays it as
// --no-ssh-agent; an explicit forward is only named.

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kmacmcfarlane/claude-sandbox/internal/tmuxpane"
)

var _ = Describe("the ssh-agent choice in resume commands (CS-LNCH-255)", func() {
	conv := "0b5e9c3a-1f2d-4e5f-8a9b-0c1d2e3f4a5b"
	m := tmuxpane.Mark{V: 1, State: tmuxpane.StateCrashed, Mode: tmuxpane.ModeClaude, Container: "c",
		Project: "/p", Conversation: conv, SSHAgentOff: true, ExitCode: 1}

	It("CS-LNCH-255: ResumeArgs, the picker, ResumeCommand and the crash hint carry --no-ssh-agent before --", func() {
		Expect(tmuxpane.ResumeArgs(m)).To(Equal([]string{"--new", "--no-worktree", "--no-ssh-agent", "--", "--resume", conv}))
		Expect(tmuxpane.ResumePickerArgs(m)).To(Equal([]string{"--new", "--no-worktree", "--no-ssh-agent", "--", "--resume"}))
		Expect(tmuxpane.ResumeCommand(m)).To(ContainSubstring("claude-sandbox --new --no-worktree --no-ssh-agent -- --resume " + conv))
		Expect(tmuxpane.CrashHint(m)).To(ContainSubstring("--no-ssh-agent"))
		plain := m
		plain.SSHAgentOff = false
		Expect(tmuxpane.ResumeArgs(plain)).NotTo(ContainElement("--no-ssh-agent"))
		Expect(tmuxpane.ResumePickerArgs(plain)).NotTo(ContainElement("--no-ssh-agent"))
	})

	It("CS-LNCH-255: the mark field is sshAgentOff, omitted when false, and a row with it validates", func() {
		b, err := json.Marshal(m)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(b)).To(ContainSubstring(`"sshAgentOff":true`))
		got, ok := tmuxpane.ParseMark(string(b))
		Expect(ok).To(BeTrue())
		Expect(got.SSHAgentOff).To(BeTrue())
		Expect(tmuxpane.ValidateRow(got)).To(BeEmpty())
		plain := m
		plain.SSHAgentOff = false
		b, _ = json.Marshal(plain)
		Expect(string(b)).NotTo(ContainSubstring("sshAgentOff"))
	})

	It("CS-LNCH-255: an explicit forward is named in unreplayed, flag and env alike", func() {
		r := tmuxpane.Record([]string{"--ssh-agent"}, "", nil, func(k string) string {
			if k == "CLAUDE_SANDBOX_SSH_AGENT" {
				return "forward"
			}
			return ""
		})
		Expect(r.Unreplayed).To(ContainElements("--ssh-agent", "CLAUDE_SANDBOX_SSH_AGENT"))
		_, unreplayed := tmuxpane.FromLabel(r.LabelValue())
		Expect(unreplayed).To(ContainElement("--ssh-agent"))
		for _, v := range []string{"0", "off", "no"} {
			r = tmuxpane.Record(nil, "", nil, func(k string) string {
				if k == "CLAUDE_SANDBOX_SSH_AGENT" {
					return v
				}
				return ""
			})
			Expect(r.Unreplayed).NotTo(ContainElement("CLAUDE_SANDBOX_SSH_AGENT"), v)
		}
	})
})
