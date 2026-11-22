# Principles

The principles that govern every default and every change in claude-sandbox:
what a sandboxed claude should do, what it must keep from the host, and how
the two are traded. Read this before changing a default, adding a config key,
or deciding between a warning and a refusal.

Argue a change against concrete people and situations: the personas (`P1`..)
and scenarios (`UC-NN`) in
[docs/personas-and-scenarios.md](docs/personas-and-scenarios.md), and its
concerns matrix (parity, isolation, transparency, unattended, multi-user). A
plan, review or decision names the personas and scenarios a change helps or
hurts.

This file has two parts. **Approved** principles are binding. **Proposed**
principles are candidates drawn from the personas doc; they bind nothing until
the operator approves them, and are listed so a plan or review can cite them
as open questions.

## Approved

*Approved by the operator 2026-10-22.*

Two operator principles govern every default and every change; weigh them
together, and with consistency and least astonishment below.

- **Host parity:** "the behavior is in alignment with what running `claude`
  outside the sandbox would do". Defaults make a sandboxed claude behave as
  plain claude on the host would. A parity feature on by default keeps a way
  to turn it off (answer 135); a deviation from parity is documented.
- **Isolation is the point:** "consider security/isolation tradeoffs when
  making it work more like vanilla claude, because after all the point of
  using a sandbox is to get SOME sort of isolation". Parity is weighed against
  the isolation the sandbox exists for, not maximised: every parity change
  states its isolation cost and keeps it bounded.
- **Corollary, transparent defaults:** any default a user must discover by
  losing something is the wrong default. Isolation a person would trip over is
  opt-in for people, default-on only for ralph's unattended loop. Two named
  exceptions: answer 102 a: `sandboxNetwork` is on by default although a
  sibling on Docker's default bridge stops being reachable by IP — softened by
  the `Network:` line every launch on it prints, which names the cost and the
  fix; and answer 173 b: `hostAccess.aws.tokenCache` defaults to `sandbox`, so
  a host `aws sso login` does not reach `--aws` sandboxes — sandboxes on one
  Claude config dir share one sign-in made inside a sandbox. Licensed because
  the read-only alternative already fails whenever the host's caches go cold,
  and sharing the host's cache writably lets a session sign out every org on
  the host and write host files through planted symlinks. Softened by the
  `AWS:` line every such launch prints, which names the cost and both fixes.

*Approved by the operator 2026-11-02: "consistency and avoiding astonishment
should be documented as valuable in this repo's Principles".* Weigh both
together with host parity and isolation.

- **Consistency:** the same setting means the same thing and behaves the same
  wherever it is set (shell environment, env file, `config.yaml`, CLI flag),
  and the same situation gets the same handling on every path (interactive,
  headless, ralph, attach/join, nested). Where a deliberate difference exists,
  it is documented with its reason. The motivating case: an `AWS_CONFIG_FILE`
  set in an env file reached the container but its file was not mounted,
  while the same value from the shell was mounted.
- **Least astonishment:** a user who knows the documented model is not
  surprised. When the launcher cannot do what a setting asks, it says so where
  the user will see it, never silently. This widens the transparent-defaults
  corollary from defaults to every setting.

### Where today's defaults stand

- `worktree`: off for interactive launches (transparent: `--resume` sees the
  repo's history), on for ralph (an unattended run is isolated).
- `hostClipboard`: on for interactive launches (parity, answer 135; never
  headless or ralph). Isolation cost: a session can overwrite the host
  clipboard; bounded by write-only, limits, local displays only.
- `sandboxNetwork`: on (parity, answer 102 a: containers resolve through the
  host's per-link split DNS; off with `sandboxNetwork: false` or
  `CLAUDE_SANDBOX_NETWORK=0`). Parity/reach cost: no reach by IP to siblings on
  Docker's default bridge (published ports still work); isolation cost:
  sandboxes can find each other by name (README "Container network and DNS").
- `dangerous`: off unless the cascade, `--dangerous` or
  `CLAUDE_SANDBOX_DANGEROUS` turns it on (parity: host claude prompts). In
  headless it overrides the SDK client's permission mode, and
  `CLAUDE_SANDBOX_DANGEROUS=0` cannot turn off a cascade `true`.
- Env allowlists (`launch.HeadlessEnv`, `launch.TerminalEnv`,
  `launch.awsEnvAllowlist`): isolation exceptions — the host's environment is
  never passed through wholesale.
- Refused env keys (`cascade.RefusedEnvKeys`): an isolation exception — an env
  file never sets loader or shell-startup variables for the root entrypoint.
- Env files kept out of child build contexts (CS-IMG-078/079): an isolation
  exception with no off switch — every child build ignores
  `.claude-sandbox/env` after the project's own `.dockerignore` rules, so a
  `COPY . …` never bakes the tokens into a layer. It works only through a
  frontend that reads `Dockerfile.dockerignore`: with an env file in the
  context, a `docker/dockerfile` 0.9 or 1.0 pin (by tag or digest, under any
  registry) is refused (exit 2) and any other
  frontend image gets one warning that it may send the file.
- `timezone`: host (parity: every create gets `-e TZ=<host zone>` unless an
  env file, an explicit value or the image's `ENV TZ` outranks it, headless
  and ralph included; off with `timezone: none` or
  `CLAUDE_SANDBOX_TIMEZONE=0`). Isolation cost: the host's zone is visible to
  the session (a fingerprinting detail); no host file or path is mounted
  (added 2026-10-27 with the host-timezone feature).

- `endOnHangup`: on (parity: claude on the host ends when its terminal
  closes; a hang-up ends the session after its turn, a busy turn capped at
  30 minutes; never ralph, headless, `--detach` or a join; off with
  `endOnHangup: false` or `CLAUDE_SANDBOX_END_ON_HANGUP=0`). Availability
  cost: an SSH drop or a mis-closed tab ends the session after its turn
  (`--resume` continues it; the next launch prints the command); the detach
  keys or `--detach` keep a session on purpose. Isolation cost: a host helper
  acts on registry records sandboxes can write, so a bridged session can hold
  another container (until the cap) or end it early (one turn's remainder)
  after that container's own terminal hung up. Stand-downs: a launcher in a
  sandbox, macOS.

- `hostAccess.aws.tokenCache`: `sandbox` with `--aws` on (answer 173 b, the
  named exception above): `~/.aws/sso/cache` and `~/.aws/cli/cache` are the
  sandboxes' own `~/.cache/claude-sandbox/aws/<key>/{sso,cli}`, one per Claude
  config dir, so sign-in, refresh and sign-out work inside. Isolation gain:
  sandboxes never write the host's sign-ins and no longer read its Identity
  Center tokens or CLI role credentials. Its limits: `~/.aws/credentials`,
  `~/.aws/login/cache` and the rest of `~/.aws` stay readable; a session with
  the docker socket can mount the host's `~/.aws` (or another config dir's
  folder) itself; scope-mates on one config dir share sign-outs, can read each
  other's tokens and plant files the others' AWS tools use. Parity cost: a host
  sign-in does not reach these sandboxes (one sign-in inside per config dir).
  Off switches: `tokenCache: host` (the host's folders, read-write: a sandbox
  sign-out signs the host out) or `readonly` (the read-only mount alone), or
  `CLAUDE_SANDBOX_AWS_TOKEN_CACHE`. Stand-downs: a folder the launcher cannot
  make the user's, a relative `CLAUDE_CONFIG_DIR` or a covering `mounts:` entry
  → `readonly`, one warning; a launcher in a sandbox without the outer's
  evidence mounts no host `~/.aws` (a private tmpfs or nothing for the caches).

- `hostAccess.ssh.agent`: forward whenever ssh access is on, for terminal
  launches (parity, answer 181 c: with `--ssh`, keys the host uses only
  through its agent work inside as on the host; one `SSH agent:` line every
  launch names the reach and the off switch). Isolation cost: a session can
  sign as the user with every loaded key (passphrase-protected and hardware
  keys included, never the key material, only while it runs), hand the agent
  on to every host the user's `ForwardAgent` names, and empty or lock the host
  agent (`ssh-add -D`/`-x`). Bounded by the `--ssh` opt-in, the source being
  the operator's own `SSH_AUTH_SOCK` (probed, refused under a read-write
  bind), and a socket-file bind, never its directory. Off switches:
  `hostAccess.ssh.agent: off`, `--no-ssh-agent`, `CLAUDE_SANDBOX_SSH_AGENT=0`;
  `forward` (or `--ssh-agent`) forwards without `~/.ssh` (agent only).
  Deviations: never ralph; headless only on an explicit `forward` (its line
  would reach only a daemon log); an env file that assigns `SSH_AUTH_SOCK` is
  left to the user's own `mounts:` (unlike answer 177 b's AWS path vars),
  with one line. Stand-downs (one warning or note, the launch goes on): no or
  a dead `SSH_AUTH_SOCK`, a source under a read-write bind, a `mounts:` entry
  covering the target, macOS, a launcher in a sandbox without the outer's
  evidence, a Docker daemon that cannot see the socket (a create retry). On
  OpenSSH 10.1+ the `--ssh` mount exposes `~/.ssh/agent/*` whatever the key.

## Proposed (awaiting operator approval)

*Not approved. Candidates the personas and scenarios show are missing. Each
names the evidence (persona and scenario ids) and how current behaviour
would change if it were adopted. Approving one moves it, as worded
then, into the Approved section with its date.*

1. **Fail closed when reach changes; warn once when only a convenience is
   lost.** When a missing, unreadable or odd input would change what the
   session can do or reach (a dropped config level, lost secrets, lost limits,
   a lost toolchain, an unverifiable guard), stop with an exit code and the
   remedy. When it only costs a convenience (clipboard, peer bridge, a cache),
   stand that feature down with one line naming it and the fix, and launch.
   *Evidence:* P9, P6, P7; UC-28, UC-32, UC-06, UC-21, UC-29, UC-27, UC-47.
   *Would change, among others:* settles UC-28's held warn-or-error question —
   an upstream `.claude-sandbox/` that cannot be searched, skipped silently
   today, would stop the launch like an unreadable `config.yaml` does; and the
   linked-worktree fallbacks (back-link mismatch, a timed-out lookup), which
   today warn and launch without the main checkout's cascade (UC-16), would
   stop the launch too.
   *Partly covered (2026-11-02):* approved least astonishment already
   requires the one line when a feature stands down; the fail-closed half
   stays proposed.

2. **Never silently change a user's files; when the launcher must, narrow
   only, say so once, and keep an off switch.** Files outside the launcher's
   own state (the project, `.gitignore`, `~/.claude.json`, settings, file
   modes) change only by an explicit command or prompt; an automatic change
   only tightens (a mode, an ignore line), is announced once, and has a key or
   flag to stop it. *Evidence:* P1, P6; UC-01, UC-27, UC-41, UC-44, UC-49,
   UC-50. *Would change:* nothing for the planned env-mode tightening
   (UC-41), which already announces itself and has an off key; the principle
   makes that the rule for every later automatic change. A sandbox claude
   deleting the host IDE's live lockfiles (UC-50) becomes a bug to fix rather
   than an open problem — although that deletion is Claude Code's own action,
   not the launcher's.

3. **Unattended and headless paths never prompt and never silently widen.**
   Ralph, headless, the tmux hooks and restore decide by config and exit
   codes; anything that widens what such a session may do (permissions,
   mounts, env) is either refused there or printed where its operator will see
   it. *Evidence:* P4, P5, P3; UC-24, UC-36, UC-08, UC-43, UC-03, UC-12.
   *Would change:* reopens the headless `dangerous` decision (CS-LNCH-067): a
   cascade `dangerous: true` would no longer override an SDK client's
   permission mode unnoticed — it would need a headless-specific opt-in, or at
   least a stderr line on every headless launch it reaches. Ralph is in scope
   too: the same cascade key reaches every ralph iteration silently today
   (UC-36), and would have to be printed in the run's banner.
   *Partly covered (2026-11-02):* approved least astonishment already asks
   that what a setting does, or cannot do, be said where the operator will
   see it; the never-prompt and refuse-or-print rules stay proposed.

4. **Secrets never reach argv, logs or images.** Tokens and webhook URLs pass
   only by file or by bare env name, never as a docker or curl argument, never
   into a notification, log or runlog, and never into an image layer or build
   context. *Evidence:* P5, P6, P9; UC-14, UC-25, UC-41, UC-24. *Would
   change:* child build contexts already exclude `.claude-sandbox/env`
   (CS-IMG-078; a frontend that cannot honour the exclusion is refused or
   warned about, CS-IMG-079), so the image half holds today; what remains is
   keeping tokens and webhook URLs out of docker and curl argv,
   notifications, logs and runlogs.

5. **Name the threat model, and every cost of a default against it, where the
   default is documented.** The model is accidental damage, not an adversarial
   agent; what is trusted by design (child Dockerfile, mounts, the Docker
   socket) is listed, and each default key's README and `scaffold/config.yaml`
   entry states its isolation cost and its off switch. *Evidence:* P9, P7;
   UC-32, UC-33, UC-34, UC-18, UC-22. *Would change:* documentation only — a
   threat-model section in the README replaces the note under "Docker socket",
   and default keys without a stated cost get one.

6. **Never break other users or other sessions.** One user's launch, build or
   config never changes what another user's or another running session's
   launch gets: per-user roots owned 0700, another uid's files refused, shared
   images and tags changed only by a deliberate update. *Evidence:* P6, P8,
   P10; UC-35, UC-41, UC-29, UC-12, UC-52, UC-10. *Would change:* a dev build
   from a worktree (UC-52) would build under its own image tags instead of
   being able to overwrite the shared `claude-sandbox`, `-tools`, `-cli` and cap tags
   every other sandbox uses; a group- or world-writable upstream config level
   (UC-35) would warn.

7. **Every ending leaves a way back.** When the launcher refuses, stops or
   loses a session, it prints the command that gets the conversation back
   (attach, resume, fork), or leaves the session where `--attach`/`--resume`
   reaches it — never a silent end. *Evidence:* P1, P3, P4; UC-04, UC-05,
   UC-06, UC-37, UC-38, UC-46, UC-26. *Would change:* a join detached with the
   detach keys would print its conversation's `--resume` line (for use once
   it ends), and a join hang-up would end the joined claude (UC-37's planned
   change) so the conversation can be resumed.

8. **One resolver per value.** Each resolved value (detach keys, worktree,
   tri-state keys, foreign paths, the config and env snapshot, the registry
   read) is computed in one place and every path uses that result, so the
   bytes checked are the bytes used and no path can forget a flag.
   *Evidence:* P9, P10; UC-14, UC-20, UC-28, UC-32. *Would change:* nothing at
   runtime; a value resolved in two places becomes a review finding.
   *Partly covered (2026-11-02):* approved consistency requires the outcome
   (one setting, one meaning, on every path and from every source); this
   principle stays proposed as the implementation rule that delivers it.

9. **Test seams never touch the real home, config or state.** Every test
   reaches the host only through a seam, and a seam left unset under
   `go test` panics before it reads or writes the real home, config dir, state
   root, temp root or `/proc`. *Evidence:* P10, P1; UC-52, UC-27, UC-44.
   *Would change:* nothing at runtime; any new read of a real host path ships
   with that guard, and one without it is a review finding.

10. **Keep the defaults list current.** A change to a default updates
    "Where today's defaults stand" above in the same change, with the
    default's cost and off switch. *Evidence:* P9, P1; UC-02, UC-19, UC-22.
    *Would change:* a change to a default that leaves this list stale becomes
    a review finding.
