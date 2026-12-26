package launch_test

// Spec: spec/launch.feature CS-LNCH-111. The baked Notification hook used to
// post a fixed "🔔 Claude Code needs your input"; with a dozen concurrent
// sandboxes that named nothing. The hook body now lives in
// bin/notify-webhook, which the tools image ships (CS-IMG-051), and the
// launcher supplies the facts the container did not have:
// CLAUDE_SANDBOX_INSTANCE, CLAUDE_SANDBOX_CONTAINER and CLAUDE_SANDBOX_MODE.
//
// The script is bash + jq + curl. These tests run it with a stub curl on a
// hermetic PATH, so nothing ever reaches a real webhook, and with an explicit
// Env, so a CLAUDE_NOTIFICATION_WEBHOOK_URL in the developer's own environment
// cannot leak in.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kmacmcfarlane/claude-sandbox/internal/cascade"
	"github.com/kmacmcfarlane/claude-sandbox/internal/launch"
)

var _ = Describe("CS-LNCH-111: the notification ping names the waiting session", func() {
	Describe("the launcher's half: the container's own identity", func() {
		var (
			home, proj string
			in         launch.Inputs
		)

		BeforeEach(func() {
			base, err := filepath.EvalSymlinks(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			home = filepath.Join(base, "home")
			proj = filepath.Join(base, "proj")
			Expect(os.MkdirAll(home, 0o755)).To(Succeed())
			Expect(os.MkdirAll(proj, 0o755)).To(Succeed())
			in = launch.Inputs{
				ProjectDir: proj,
				Home:       home,
				HostUID:    1000,
				HostGID:    1000,
				HostUser:   "tester",
				Getenv:     func(string) string { return "" },
				TempDir:    filepath.Join(base, "shadow"),
				ImageName:  "claude-sandbox-proj",
				Instance:   "otter",
				Out:        &strings.Builder{},
				Err:        &strings.Builder{},
			}
			Expect(os.MkdirAll(in.TempDir, 0o755)).To(Succeed())
		})

		build := func() *launch.Plan {
			p, err := launch.Build(in)
			Expect(err).NotTo(HaveOccurred())
			return p
		}

		It("CS-LNCH-111: exports the instance noun and the container name", func() {
			p := build()
			Expect(p.EnvFlags).To(ContainElement("CLAUDE_SANDBOX_INSTANCE=otter"))
			Expect(p.EnvFlags).To(ContainElement("CLAUDE_SANDBOX_CONTAINER=" + p.ContainerName))
			Expect(p.ContainerName).To(HaveSuffix("-otter"))
			// They reach the container the same way the pid class does.
			Expect(p.CreateArgs(proj)).To(ContainElements("-e", "CLAUDE_SANDBOX_INSTANCE=otter"))
		})

		It("CS-LNCH-111: exports the mode as the claude-sandbox.mode label has it", func() {
			Expect(build().EnvFlags).To(ContainElement("CLAUDE_SANDBOX_MODE=claude"))
			in.Headless = true
			p := build()
			Expect(p.EnvFlags).To(ContainElement("CLAUDE_SANDBOX_MODE=" + launch.ModeHeadless))
			Expect(p.Labels).To(ContainElement("claude-sandbox.mode=" + launch.ModeHeadless))
			// Never the join marker: that rides a join's own exec (CS-SESS-075).
			Expect(p.EnvFlags).NotTo(ContainElement(HavePrefix("CLAUDE_SANDBOX_JOINED=")))
		})

		It("CS-LNCH-111: ralph has no noun, so it gets the container name only — as with the label", func() {
			in.RalphMode = true
			in.Instance = ""
			p := build()
			Expect(p.EnvFlags).NotTo(ContainElement(HavePrefix("CLAUDE_SANDBOX_INSTANCE=")))
			Expect(p.Labels).To(ContainElement("claude-sandbox.instance="))
			Expect(p.EnvFlags).To(ContainElement("CLAUDE_SANDBOX_CONTAINER=" + p.ContainerName))
			Expect(p.EnvFlags).To(ContainElement("CLAUDE_SANDBOX_MODE=ralph"))
			Expect(p.ContainerName).To(HaveSuffix("-ralph"))
		})

		It("CS-LNCH-111: neither is in the config fingerprint — a new session is not drift", func() {
			in.Cfg = &cascade.Config{}
			first := build()
			in.Instance = "heron"
			second := build()
			Expect(second.ContainerName).NotTo(Equal(first.ContainerName))
			Expect(second.EnvFlags).To(ContainElement("CLAUDE_SANDBOX_INSTANCE=heron"))
			Expect(second.ConfigHash).To(Equal(first.ConfigHash))
		})
	})

	Describe("CS-LNCH-184: CLAUDE_SANDBOX_TRACK_IN_HOST", func() {
		var in launch.Inputs
		BeforeEach(func() {
			base, err := filepath.EvalSymlinks(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			in = launch.Inputs{
				ProjectDir: filepath.Join(base, "proj"), Home: filepath.Join(base, "home"),
				HostUID: 1000, HostGID: 1000, HostUser: "tester",
				Getenv:    func(string) string { return "" },
				TempDir:   filepath.Join(base, "shadow"),
				ImageName: "claude-sandbox-proj", Instance: "otter",
				Out: &strings.Builder{}, Err: &strings.Builder{},
			}
			for _, d := range []string{in.ProjectDir, in.Home, in.TempDir} {
				Expect(os.MkdirAll(d, 0o755)).To(Succeed())
			}
		})
		// merged runs the real cascade merge over files, root first.
		merged := func(files ...string) {
			var snap []cascade.ConfigFile
			for i, c := range files {
				snap = append(snap, cascade.ConfigFile{Path: filepath.Join("/x", string(rune('a'+i)), "config.yaml"), Content: []byte(c)})
			}
			cfg, err := cascade.LoadSnapshot(snap)
			Expect(err).NotTo(HaveOccurred())
			in.Cfg = cfg
		}
		build := func() *launch.Plan {
			p, err := launch.Build(in)
			Expect(err).NotTo(HaveOccurred())
			return p
		}
		const key = "CLAUDE_SANDBOX_TRACK_IN_HOST="

		It("CS-LNCH-184: exports true", func() {
			merged("trackInHost: true\n")
			p := build()
			Expect(p.EnvFlags).To(ContainElement(key + "true"))
			Expect(p.CreateArgs(in.ProjectDir)).To(ContainElements("-e", key+"true"))
		})
		It("CS-LNCH-184: exports false when explicitly false", func() {
			merged("trackInHost: false\n")
			Expect(build().EnvFlags).To(ContainElement(key + "false"))
		})
		It("CS-LNCH-184: is unset when no config defines it", func() {
			merged("memoryLimit: 4g\n")
			Expect(build().EnvFlags).NotTo(ContainElement(HavePrefix(key)))
			in.Cfg = nil
			Expect(build().EnvFlags).NotTo(ContainElement(HavePrefix(key)))
		})
		It("CS-LNCH-184: inherits an upstream-only definition and lets a local one win", func() {
			merged("trackInHost: true\n", "memoryLimit: 4g\n")
			Expect(build().EnvFlags).To(ContainElement(key + "true"))
			merged("trackInHost: true\n", "trackInHost: false\n")
			Expect(build().EnvFlags).To(ContainElement(key + "false"))
		})
		It("CS-LNCH-184: headless and ralph get it too", func() {
			merged("trackInHost: true\n")
			in.Headless = true
			Expect(build().EnvFlags).To(ContainElement(key + "true"))
			in.Headless = false
			in.RalphMode = true
			in.Instance = ""
			Expect(build().EnvFlags).To(ContainElement(key + "true"))
		})
		It("CS-LNCH-184: two launches with identical config hash alike with the variable present", func() {
			merged("trackInHost: true\n")
			a := build()
			Expect(a.EnvFlags).To(ContainElement(key + "true"))
			Expect(build().ConfigHash).To(Equal(a.ConfigHash))
		})
	})

	Describe("the script's half: what it posts", func() {
		var (
			root, bindir, cfg, sink string
			run                     func(stdin string, env ...string)
		)

		BeforeEach(func() {
			root = GinkgoT().TempDir()
			bindir = filepath.Join(root, "bin")
			cfg = filepath.Join(root, "cfg")
			sink = filepath.Join(root, "sink")
			for _, d := range []string{bindir, filepath.Join(cfg, "sessions")} {
				Expect(os.MkdirAll(d, 0o755)).To(Succeed())
			}
			// A hermetic PATH: only the tools the script uses. A missing one
			// fails the spec rather than skipping — the image ships them all.
			bash, err := exec.LookPath("bash")
			Expect(err).NotTo(HaveOccurred(), "bash is required for the CS-LNCH-111 script tests")
			for _, tool := range []string{"jq", "cat"} {
				p, err := exec.LookPath(tool)
				Expect(err).NotTo(HaveOccurred(), "%s is required for the CS-LNCH-111 script tests", tool)
				Expect(os.Symlink(p, filepath.Join(bindir, tool))).To(Succeed())
			}
			// The stub curl: it records its argv (one per line), the -K
			// config it was handed and the request body instead of making a
			// request. Nothing in this suite can reach a real webhook.
			cat := filepath.Join(bindir, "cat")
			stub := "#!/bin/bash\ncfg=''\nprev=''\nfor a in \"$@\"; do [ \"$prev\" = -K ] && cfg=$a; prev=$a; done\n" +
				"printf '%s\\n' \"$@\" > " + sink + ".argv\n" +
				"{ " + cat + " \"$cfg\"; " + cat + "; } > " + sink + "\n"
			Expect(os.WriteFile(filepath.Join(bindir, "curl"), []byte(stub), 0o755)).To(Succeed())

			script, err := filepath.Abs(filepath.Join("..", "..", "bin", "notify-webhook"))
			Expect(err).NotTo(HaveOccurred())
			run = func(stdin string, extra ...string) {
				cmd := exec.Command(bash, script)
				cmd.Stdin = strings.NewReader(stdin)
				// An explicit Env: the developer's own
				// CLAUDE_NOTIFICATION_WEBHOOK_URL, CLAUDE_PID and
				// CLAUDE_CODE_SESSION_ID must not leak in.
				cmd.Env = append([]string{
					"PATH=" + bindir,
					"HOME=" + filepath.Join(root, "home"),
					"CLAUDE_CONFIG_DIR=" + cfg,
				}, extra...)
				out, err := cmd.CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), "the hook must never fail a session: %s", out)
				Expect(string(out)).To(BeEmpty(), "the hook must be silent")
			}
		})

		// posted returns the URL curl was given and the "content" of the JSON
		// body, or ok=false when nothing was posted at all.
		posted := func() (url, content string, ok bool) {
			raw, err := os.ReadFile(sink)
			if err != nil {
				return "", "", false
			}
			// The -K config: globoff (no {}/[] globbing), then the URL.
			lines := strings.SplitN(string(raw), "\n", 3)
			Expect(lines).To(HaveLen(3), "stub curl wrote no body: %q", raw)
			Expect(lines[0]).To(Equal("globoff"))
			cfgLine, body := lines[1], lines[2]
			Expect(cfgLine).To(HavePrefix(`url = "`))
			url = strings.TrimSuffix(strings.TrimPrefix(cfgLine, `url = "`), `"`)
			// The URL reaches curl only through -K, never through argv.
			argv, err := os.ReadFile(sink + ".argv")
			Expect(err).NotTo(HaveOccurred())
			Expect(string(argv)).NotTo(ContainSubstring(url))
			Expect(string(argv)).To(ContainSubstring("--data-binary\n@-\n"))
			var m map[string]any
			Expect(json.Unmarshal([]byte(body), &m)).To(Succeed(), "body must be valid JSON: %s", body)
			// Exactly these three keys: nothing else leaves the container.
			Expect(m).To(HaveLen(3))
			// flags 4 = SUPPRESS_EMBEDS: no link in a name unfurls.
			Expect(m).To(HaveKeyWithValue("flags", 4.0))
			// No interpolated text can become an @everyone.
			Expect(m).To(HaveKeyWithValue("allowed_mentions", map[string]any{"parse": []any{}}))
			content, isStr := m["content"].(string)
			Expect(isStr).To(BeTrue())
			return url, content, true
		}

		const hookURL = "CLAUDE_NOTIFICATION_WEBHOOK_URL=https://webhook.invalid/hook"

		payload := func(sessionID, msg, kind string) string {
			b, err := json.Marshal(map[string]string{
				"session_id":        sessionID,
				"transcript_path":   filepath.Join(root, "projects", "slug", sessionID+".jsonl"),
				"cwd":               "/ws/fromcwd",
				"hook_event_name":   "Notification",
				"message":           msg,
				"notification_type": kind,
			})
			Expect(err).NotTo(HaveOccurred())
			return string(b)
		}

		// record writes a peer-registry record the way Claude Code does:
		// <config dir>/sessions/<pid>.json.
		record := func(pid, sessionID, name string) {
			b, err := json.Marshal(map[string]any{
				"pid": 0, "sessionId": sessionID, "name": name, "nameSource": "user",
				"peerToken": "SECRET-TOKEN", "messagingSocketPath": "/secret/sock",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(filepath.Join(cfg, "sessions", pid+".json"), b, 0o644)).To(Succeed())
		}

		const permMsg = "Claude needs your permission to use Bash"
		const idleMsg = "Claude is waiting for your input"

		It("CS-LNCH-111: a permission ping names the session, noun, project, tool and container", func() {
			record("4242", "SID", "email-de")
			run(payload("SID", permMsg, "permission_prompt"),
				hookURL,
				"CLAUDE_PID=4242",
				"CLAUDE_SANDBOX_INSTANCE=kite",
				"CLAUDE_SANDBOX_CONTAINER=claude-sandbox-communications-email-e84557-kite",
				"CLAUDE_SANDBOX_MODE=claude",
				"HOME=/home/rt",
				"CLAUDE_SANDBOX_PROJECT_DIR=/home/rt/work/communications/email")

			url, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(url).To(Equal("https://webhook.invalid/hook"))
			Expect(content).To(Equal(
				"🔐 **`email-de`** (kite) · `communications/email` — needs your permission\n" +
					"Claude needs your permission to use Bash\n" +
					"`claude-sandbox-communications-email-e84557-kite`"))
			// Only the last two components of the project; never the URL, no
			// attach command, and nothing else from the registry record.
			Expect(content).NotTo(ContainSubstring("/home/rt"))
			Expect(content).NotTo(ContainSubstring("--attach"))
			Expect(content).NotTo(ContainSubstring("webhook.invalid"))
			Expect(content).NotTo(ContainSubstring("SECRET"))
			Expect(content).NotTo(ContainSubstring("/secret"))
		})

		It("CS-LNCH-111: an idle ping quotes no message, and the project falls back to cwd", func() {
			record("17", "RID", "email-de")
			run(payload("RID", idleMsg, "idle_prompt"),
				hookURL, "CLAUDE_PID=17", "CLAUDE_SANDBOX_INSTANCE=kite",
				"CLAUDE_SANDBOX_CONTAINER=claude-sandbox-communications-email-e84557-kite")

			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("⏸ **`email-de`** (kite) · `ws/fromcwd` — waiting for your reply\n" +
				"`claude-sandbox-communications-email-e84557-kite`"))
		})

		It("CS-LNCH-111: a one-component project path gives one component", func() {
			run(payload("SID", idleMsg, "idle_prompt"), hookURL,
				"CLAUDE_SANDBOX_INSTANCE=kite", "CLAUDE_SANDBOX_PROJECT_DIR=/solo")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("⏸ **kite** · `solo` — waiting for your reply"))
		})

		It("CS-LNCH-111: the session id may come from CLAUDE_CODE_SESSION_ID", func() {
			record("17", "ENVSID", "from-env")
			run(`{"notification_type":"idle_prompt"}`, hookURL,
				"CLAUDE_PID=17", "CLAUDE_CODE_SESSION_ID=ENVSID")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("⏸ **`from-env`** — waiting for your reply"))
		})

		It("CS-LNCH-111: reads only this session's record, and only when its sessionId matches", func() {
			// A record at this pid left by another session names nothing.
			record("17", "SOMEONE-ELSE", "not-me")
			// Another session's record, at a different pid, is never read —
			// even though its sessionId would match.
			record("99", "SID", "wrong-file")
			run(payload("SID", idleMsg, "idle_prompt"), hookURL,
				"CLAUDE_PID=17", "CLAUDE_SANDBOX_INSTANCE=otter")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).NotTo(ContainSubstring("not-me"))
			Expect(content).NotTo(ContainSubstring("wrong-file"))
			Expect(content).To(HavePrefix("⏸ **otter** · "))
		})

		It("CS-LNCH-111: a CLAUDE_PID that is not a number cannot name another file", func() {
			Expect(os.WriteFile(filepath.Join(cfg, "evil.json"),
				[]byte(`{"sessionId":"SID","name":"PWNED"}`), 0o644)).To(Succeed())
			run(payload("SID", idleMsg, "idle_prompt"), hookURL,
				"CLAUDE_PID=../evil", "CLAUDE_SANDBOX_INSTANCE=otter")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).NotTo(ContainSubstring("PWNED"))
		})

		It("CS-LNCH-111, CS-SESS-075: a joined session drops the noun and says it is joined", func() {
			record("17", "SID", "email-de")
			run(payload("SID", idleMsg, "idle_prompt"), hookURL, "CLAUDE_PID=17",
				"CLAUDE_SANDBOX_INSTANCE=kite", "CLAUDE_SANDBOX_CONTAINER=cs-kite",
				"CLAUDE_SANDBOX_PROJECT_DIR=/w/communications/email",
				"CLAUDE_SANDBOX_MODE=claude", "CLAUDE_SANDBOX_JOINED=1")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("⏸ **`email-de`** · `communications/email` — waiting for your reply\n" +
				"`cs-kite` · joined session"))
			Expect(content).NotTo(ContainSubstring("(kite)"))
			Expect(content).NotTo(ContainSubstring("--attach"))
		})

		It("CS-LNCH-111: a headless session says it is a background session", func() {
			record("17", "SID", "email-de")
			run(payload("SID", permMsg, "permission_prompt"), hookURL, "CLAUDE_PID=17",
				"CLAUDE_SANDBOX_INSTANCE=kite", "CLAUDE_SANDBOX_CONTAINER=cs-kite",
				"CLAUDE_SANDBOX_PROJECT_DIR=/w/communications/email",
				"CLAUDE_SANDBOX_MODE=headless")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("🔐 **`email-de`** (kite) · `communications/email` — needs your permission\n" +
				"Claude needs your permission to use Bash\n" +
				"`cs-kite` · background session (Paseo)"))
		})

		It("CS-LNCH-111: an unknown kind gets the neutral symbol and phrase", func() {
			run(payload("SID", "whatever", "auth_success"), hookURL,
				"CLAUDE_SANDBOX_INSTANCE=kite", "CLAUDE_SANDBOX_CONTAINER=cs-kite")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("🔔 **kite** · `ws/fromcwd` — needs your input\n`cs-kite`"))
		})

		It("CS-LNCH-111: an unset webhook URL posts nothing at all", func() {
			run(payload("SID", idleMsg, "idle_prompt"), "CLAUDE_SANDBOX_INSTANCE=otter")
			_, _, ok := posted()
			Expect(ok).To(BeFalse())
		})

		It("CS-LNCH-111: keeps the identity it has when the payload is unusable", func() {
			// jq cannot parse it; the env still names the session.
			run("not json at all", hookURL,
				"CLAUDE_SANDBOX_CONTAINER=claude-sandbox-w-p-a1b2c3-ralph",
				"CLAUDE_SANDBOX_MODE=ralph",
				"CLAUDE_SANDBOX_PROJECT_DIR=/w/myproj")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("🔔 `w/myproj` — needs your input\n" +
				"`claude-sandbox-w-p-a1b2c3-ralph`"))
		})

		It("CS-LNCH-111: the container alone still identifies the session", func() {
			run("{}", hookURL, "CLAUDE_SANDBOX_CONTAINER=cs-x")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("🔔 needs your input\n`cs-x`"))
		})

		It("CS-LNCH-111: degrades to the line it posted before when nothing identifies the session", func() {
			run("", hookURL)
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("🔔 Claude Code needs your input"))
		})

		It("CS-LNCH-111: degrades to that line when jq is missing, and still exits 0", func() {
			Expect(os.Remove(filepath.Join(bindir, "jq"))).To(Succeed())
			record("17", "SID", "named")
			run(payload("SID", idleMsg, "idle_prompt"),
				hookURL, "CLAUDE_PID=17", "CLAUDE_SANDBOX_INSTANCE=otter")
			raw, err := os.ReadFile(sink)
			Expect(err).NotTo(HaveOccurred())
			body := strings.SplitN(string(raw), "\n", 3)[2]
			Expect(body).To(MatchJSON(`{"content":"🔔 Claude Code needs your input","allowed_mentions":{"parse":[]},"flags":4}`))
		})

		It("CS-LNCH-111: exits 0 when curl itself is missing", func() {
			Expect(os.Remove(filepath.Join(bindir, "curl"))).To(Succeed())
			run(payload("SID", idleMsg, "idle_prompt"), hookURL, "CLAUDE_SANDBOX_INSTANCE=otter")
			_, _, ok := posted()
			Expect(ok).To(BeFalse())
		})

		It("CS-LNCH-111: JSON-escapes quotes, and strips backticks and control characters", func() {
			record("17", "SID", "say \"hi\" `rm` \\ back\nslash")
			long := "Claude needs your permission to use " + strings.Repeat("A", 400)
			run(payload("SID", long, "permission_prompt"), hookURL,
				"CLAUDE_PID=17", "CLAUDE_SANDBOX_INSTANCE=ot`ter", "CLAUDE_SANDBOX_CONTAINER=cs-x")

			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			// A noun the launcher could not have picked goes in a code span.
			Expect(content).To(ContainSubstring("**`say \"hi\"  rm  \\ back slash`** (`ot ter`)"))
			// The message is cut at 160 codepoints.
			Expect(content).To(ContainSubstring("\nClaude needs your permission to use AAAA"))
			Expect(content).NotTo(ContainSubstring(strings.Repeat("A", 160-len("Claude needs your permission to use ")+1)))
			// No injected line breaks: header, message, container.
			Expect(strings.Split(content, "\n")).To(HaveLen(3))
		})

		It("CS-LNCH-111: a name cannot become live markdown: it sits in a bold code span", func() {
			record("17", "SID", "[x](http://y) _a_ @everyone")
			run(payload("SID", "Claude needs your permission to use mcp__gh__create_issue", "permission_prompt"),
				hookURL, "CLAUDE_PID=17", "CLAUDE_SANDBOX_INSTANCE=otter", "CLAUDE_SANDBOX_CONTAINER=cs-x")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(HavePrefix("🔐 **`[x](http://y) _a_ @everyone`** (otter)"))
			// A tool name with markdown characters goes in a code span.
			Expect(content).To(ContainSubstring("\nClaude needs your permission to use `mcp__gh__create_issue`\n"))
		})

		It("CS-LNCH-111: a \"*\" in the name cannot close the bold early", func() {
			record("17", "SID", "x** [y](http://e) **")
			run(payload("SID", idleMsg, "idle_prompt"), hookURL, "CLAUDE_PID=17",
				"CLAUDE_SANDBOX_INSTANCE=otter", "CLAUDE_SANDBOX_PROJECT_DIR=/a/b")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("⏸ **`x   [y](http://e)`** (otter) · `a/b` — waiting for your reply"))
			// The only "*" left are the bold's own two pairs.
			Expect(strings.Count(content, "*")).To(Equal(4))
		})

		It("CS-LNCH-111: a code-spanned noun inside bold, with no name, has no \"*\" either", func() {
			run(payload("SID", idleMsg, "idle_prompt"), hookURL,
				"CLAUDE_SANDBOX_INSTANCE=Ot**ter", "CLAUDE_SANDBOX_PROJECT_DIR=/a/b")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("⏸ **`Ot  ter`** · `a/b` — waiting for your reply"))
		})

		DescribeTable("CS-LNCH-111: a permission message starting with a list marker is code-spanned",
			func(msg string) {
				run(payload("SID", msg, "permission_prompt"), hookURL, "CLAUDE_SANDBOX_INSTANCE=otter")
				_, content, ok := posted()
				Expect(ok).To(BeTrue())
				Expect(content).To(HaveSuffix("\n`" + msg + "`"))
			},
			Entry("dash", "- 1. x"),
			Entry("number", "1. x"),
		)

		DescribeTable("CS-LNCH-111: project paths and missing containers",
			func(want string, env ...string) {
				run(`{"notification_type":"idle_prompt"}`, append([]string{hookURL}, env...)...)
				_, content, ok := posted()
				Expect(ok).To(BeTrue())
				Expect(content).To(Equal(want))
			},
			Entry("a trailing slash", "⏸ **otter** · `a/b` — waiting for your reply",
				"CLAUDE_SANDBOX_INSTANCE=otter", "CLAUDE_SANDBOX_PROJECT_DIR=/a/b/"),
			Entry("the root has no project segment", "⏸ **otter** — waiting for your reply",
				"CLAUDE_SANDBOX_INSTANCE=otter", "CLAUDE_SANDBOX_PROJECT_DIR=/"),
			Entry("joined with no container: the tag alone", "⏸ `a/b` — waiting for your reply\njoined session",
				"CLAUDE_SANDBOX_INSTANCE=otter", "CLAUDE_SANDBOX_PROJECT_DIR=/a/b", "CLAUDE_SANDBOX_JOINED=1"),
			Entry("headless with no container: the tag alone", "⏸ **otter** · `a/b` — waiting for your reply\nbackground session (Paseo)",
				"CLAUDE_SANDBOX_INSTANCE=otter", "CLAUDE_SANDBOX_PROJECT_DIR=/a/b", "CLAUDE_SANDBOX_MODE=headless"),
		)

		It("CS-LNCH-111: a permission message without the fixed prefix is code-spanned whole", func() {
			run(payload("SID", "use *this* [now](http://y)", "permission_prompt"),
				hookURL, "CLAUDE_SANDBOX_INSTANCE=otter")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(HaveSuffix("\n`use *this* [now](http://y)`"))
		})

		It("CS-LNCH-111: a project path with markdown characters stays in its code span", func() {
			run(payload("SID", idleMsg, "idle_prompt"), hookURL,
				"CLAUDE_SANDBOX_INSTANCE=otter", "CLAUDE_SANDBOX_PROJECT_DIR=/srv/[a](http:/y)/p`q")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("⏸ **otter** · `y)/p q` — waiting for your reply"))
		})

		It("CS-LNCH-111: a URL with {} or [] reaches curl unglobbed, via the config only", func() {
			run(payload("SID", idleMsg, "idle_prompt"),
				"CLAUDE_NOTIFICATION_WEBHOOK_URL=https://webhook.invalid/h/{a,b}[1-2]",
				"CLAUDE_SANDBOX_INSTANCE=otter")
			url, _, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(url).To(Equal("https://webhook.invalid/h/{a,b}[1-2]"))
			argv, err := os.ReadFile(sink + ".argv")
			Expect(err).NotTo(HaveOccurred())
			Expect(string(argv)).NotTo(ContainSubstring("webhook.invalid"))
		})

		It("CS-LNCH-111: exits 0 with neither HOME nor CLAUDE_CONFIG_DIR set, and on a NUL byte", func() {
			bash, err := exec.LookPath("bash")
			Expect(err).NotTo(HaveOccurred())
			script, err := filepath.Abs(filepath.Join("..", "..", "bin", "notify-webhook"))
			Expect(err).NotTo(HaveOccurred())
			cmd := exec.Command(bash, script)
			cmd.Stdin = strings.NewReader("{\"session_id\":\"SID\"}\x00junk")
			cmd.Env = []string{"PATH=" + bindir, hookURL, "CLAUDE_PID=17", "CLAUDE_SANDBOX_INSTANCE=otter"}
			out, err := cmd.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "%s", out)
			Expect(string(out)).To(BeEmpty())
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(ContainSubstring("**otter**"))
		})

		It("CS-LNCH-111: truncates by codepoint, never splitting a multibyte character", func() {
			record("17", "SID", strings.Repeat("é", 200))
			run(payload("SID", idleMsg, "idle_prompt"), hookURL, "CLAUDE_PID=17")
			_, content, ok := posted()
			Expect(ok).To(BeTrue())
			Expect(content).To(Equal("⏸ **`" + strings.Repeat("é", 80) + "`** · `ws/fromcwd` — waiting for your reply"))
		})
	})

	It("CS-LNCH-111: the drop-in runs the script and still swallows its failure", func() {
		var m struct {
			Hooks struct {
				Notification []struct {
					Matcher string `json:"matcher"`
					Hooks   []struct {
						Type    string `json:"type"`
						Command string `json:"command"`
					} `json:"hooks"`
				} `json:"Notification"`
			} `json:"hooks"`
		}
		Expect(json.Unmarshal(repoFile("notification-hooks.json"), &m)).To(Succeed())
		Expect(m.Hooks.Notification).To(HaveLen(1))
		// The matcher is matched against notification_type (Claude Code 2.1.280),
		// not against message.
		Expect(m.Hooks.Notification[0].Matcher).To(Equal("idle_prompt|permission_prompt"))
		Expect(m.Hooks.Notification[0].Hooks).To(HaveLen(1))
		Expect(m.Hooks.Notification[0].Hooks[0].Type).To(Equal("command"))
		Expect(m.Hooks.Notification[0].Hooks[0].Command).To(
			Equal("/opt/claude-sandbox/bin/notify-webhook || true"))
	})
})
