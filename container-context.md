# Container Environment

You are running inside a **claude-sandbox** Docker container (Debian bookworm-slim).

## Installed Software (Base Image)

- **Git** — full CLI
- **Docker CLI + Compose + Buildx plugins** — talks to the host Docker daemon (no daemon inside the container); `docker build` uses BuildKit
- **Node.js 22** (LTS)
- **Python 3** — virtual environment at `/opt/claude-sandbox/venv` (activated by default)
  - Pre-installed: `ruamel.yaml`
  - Install packages with `pip install <package>` (no `--break-system-packages` or `sudo` needed; `--user` does not work in this venv). Installs live in this container only and die with the container — a package needed every session belongs in the child Dockerfile
- **Claude Code CLI** — native install under `~/.local/bin/claude`, copied in from the `claude-sandbox-cli` image at launch (it is not part of the base image)
- **Build tools** — `build-essential` (gcc, g++, make, libc-dev) for compiling C/C++ extensions
- **Utilities:** curl, jq, less, gnupg, openssh-client, poppler-utils (pdftotext, pdfinfo)

Additional project-specific tools (language servers, compilers, runtimes, etc.)
may be installed via the child Dockerfile (`.claude-sandbox/Dockerfile`). Check
`which` or `--version` to discover available tools.

## Missing Tools

If you need a tool that is not installed, **stop and tell the operator** which
tool is missing and where it belongs (the host, or the sandbox image) before
attempting workarounds. The permanent fix for the image is the project's child
Dockerfile (`.claude-sandbox/Dockerfile`). A skill with its own missing-tool
rule, such as dev-flow research, follows that rule instead.

## LSP Setup

The base image ships no language servers; a child Dockerfile may add them. If
gopls, typescript-language-server or pyright is installed, install the matching
`claude-plugins-official` LSP plugin natively, with `/plugin install` or from
Bash:

- `claude plugin install gopls-lsp@claude-plugins-official`
- `claude plugin install typescript-lsp@claude-plugins-official`
- `claude plugin install pyright-lsp@claude-plugins-official`

If the marketplace is unknown, run
`claude plugin marketplace add anthropics/claude-plugins-official` first. Restart
Claude Code (or `/reload-plugins`) afterwards, and verify with
`claude plugin details <plugin>@claude-plugins-official` or `claude plugin list`.
The install writes the config dir's `plugins/installed_plugins.json` and
`settings.json`, which are the host's files, so it is a one-time setup shared by
every sandbox, and the `enabledPlugins` entries also reach host (non-sandbox)
sessions. `setup-lsp-plugins` has been removed; if a project doc (for example an
older `.claude-sandbox/agent/LSP_TOOLS.md`) tells you to run it, run the
`claude plugin install` commands above instead — do not stop to ask for it.

## Container Details

- The project is mounted at its real host path so `docker compose` volume resolution works against the host daemon.
- Files you create are owned by the host user (UID/GID remapping handled by the entrypoint).
- **Memory is capped, with swap off.** `$CLAUDE_SANDBOX_MEMORY_LIMIT` is this
  container's limit (e.g. `8g`) and `$CLAUDE_SANDBOX_MEMORY_LIMIT_SOURCE` the
  `.claude-sandbox/config.yaml` that set it (`default` when none did). Past
  the limit the kernel's OOM killer kills the process that allocated — a
  test binary, a compiler, or `claude` itself, which ends the session. Keep
  build/test parallelism bounded (`ginkgo --procs=N`, `go test -p N`,
  `make -jN`) rather than defaulting to one worker per host CPU; a
  `Killed` / exit 137 from a tool usually means this. Sandboxes are also
  the host's preferred OOM victims (`oom_score_adj` 500 by default, the
  `oomScoreAdj` key; see `/proc/self/oom_score_adj`): when the HOST runs out
  of memory, the kernel normally kills the largest process across all
  sandboxes before the desktop — unless one host process holds a large share
  of RAM + swap — so a kill can come even while this container is under its
  own limit. `/sys/fs/cgroup/memory.events` tells which: `oom_kill` counts
  every OOM kill in this container, while `oom` rises only when the
  container reaches its own limit.
- **Sibling sandboxes are discoverable by name.** Every sandbox container is its own
  PID namespace, so the launcher assigns each one a PID class
  (`CLAUDE_SANDBOX_PID_CLASS`) and the entrypoint lands `claude` on a PID no
  other sandbox uses; Claude Code's local session registry
  (`~/.claude/sessions/<pid>.json`) is shared through the mounted config dir, so
  `/peers` and `SendMessage` reach sessions in other sandboxes without Remote
  Control. Sessions Claude spawns itself (`--bg`, `/bg`) are not slotted.
  Discovery reaches only sandboxes that share this session's config directory:
  the registry and the socket root both live under `CLAUDE_CONFIG_DIR`, so a
  tree exporting its own does not appear. The `sharedPeerRegistry: true`
  config key (off by default) bridges that: every opted-in container mounts
  one shared folder, `~/.local/state/claude-sandbox-peers` (the old
  `~/.cache/claude-sandbox/peers` while any container still mounts it — the
  launcher drains, then switches; usually at the first launch after a
  reboot), at the same path, uses its `sessions/` as the registry and has
  `XDG_RUNTIME_DIR` pointed at it, so every session's advertised socket
  address (`$XDG_RUNTIME_DIR/cc-socks/<pid>.sock`) is valid in every bridged
  container. `XDG_RUNTIME_DIR` names the root this session actually uses, and
  `$XDG_RUNTIME_DIR/sessions` is its registry. Scratchpads stay under
  `CLAUDE_CODE_TMPDIR` and do not move. `XDG_RUNTIME_DIR` is set for the
  whole container, though: other tools that use it (dbus, gpg, podman,
  pulse) also write their runtime files into that shared folder, which
  persists on the host and is visible to every other bridged container, so
  do not point runtime state you want private there, and expect name
  collisions for fixed-name sockets. The launcher prints a
  `Peer registry: shared (…)` line when it is on. That bridge REPLACES the
  per-tree registry rather than adding to it, so a bridged session sees only
  the other sessions launched (or relaunched) with the key on. A plain host
  `claude` (run outside any sandbox) never joins this bridge either way: its
  record lands in the real `sessions/`, which this overmount hides inside
  every bridged container, and its socket binds under the host's own runtime
  dir (typically `/run/user/<uid>/cc-socks`), a path no container mounts. An
  unbridged sandbox shares that real registry, so the host may list it —
  messaging it is unverified — but the sandbox cannot reach the host's socket
  either way. No config key changes this.
- **A name the user gives may be a session's title, not its peer name.**
  `/rename` and `--name` set the peer name, but an automatic title (`aiTitle`)
  on a session with a derived name (`nameSource` `derived`), or a title the
  session was since renamed away from, lives only in its transcript. Before
  saying a session is not running, map the title to a peer: a title often
  matches several transcripts (titles get reused, most are ended sessions), and
  a match on an old title returns the current peer name. A title containing `"`
  or `\` is stored escaped, so type it escaped.

  ```sh
  C=${CLAUDE_CONFIG_DIR:-$HOME/.claude}; T='the title'
  ids=$(grep -lF -e "\"customTitle\":\"$T\"" -e "\"aiTitle\":\"$T\"" -e "\"agentName\":\"$T\"" "$C"/projects/*/*.jsonl | sed 's|.*/||; s|\.jsonl$||')
  jq -r --arg ids "$ids" 'select(.sessionId as $s | $ids | split("\n") | index($s)) | .name' "$C"/sessions/*.json | sort -u
  ```

  The names printed are the ones to pass to `SendMessage`. No name means the
  session is not running, is not on this registry, or keeps its transcripts under
  another config folder (then ask the user for its peer name). A record can
  outlive its session: check the name against the live peer list (`/peers`)
  before or after a failed `SendMessage`. These fields are Claude Code internals
  and may change.
- **A derived peer name can change at a restart.** A name set with `/rename`
  or `--name` stays; a derived one (`nameSource` `derived`) is the folder name
  plus a suffix that is usually drawn again each time claude starts, so after a
  restart look for the same folder prefix, not the same name. Whatever the name,
  a restart usually moves the session to a new pid, so its socket path and
  `[ref]` change; a `[ref]` can also grow longer while a session runs, when
  another peer's ref starts with the same characters. A session others will
  address over a long task should ask the operator for `/rename <exact name>`
  (e.g. `<ticket> - review`), or be launched with `--name`. Never write a
  derived peer name or a `[ref]` into a durable record (a ticket, a stage file,
  a commit): name the role ("the reviewer session") or a `/rename`d name. After
  your own restart, read your current name (`jq -r .name
  "${CLAUDE_CONFIG_DIR:-$HOME/.claude}/sessions/$CLAUDE_PID.json"`) and tell the
  sessions you work with. Before sending to a peer you last heard from before a
  restart, check `ListAgents` again instead of reusing an old name or ref; an
  older record may still show the old name, so use the one the live list shows.
- **You may be inside a worktree.** Ralph runs by default, and interactive
  sessions launched with `--worktree` (or config `worktree: true`), start
  `claude` with `--worktree <name>`, so your working directory is
  `<project>/.claude/worktrees/<name>` on branch `worktree-<name>`, and the
  harness blocks edits to the shared checkout. The project root is always
  `$CLAUDE_SANDBOX_PROJECT_DIR` (`git rev-parse --git-common-dir` finds it too);
  `.claude-sandbox/` (config, env, ralph runtime, the stop file)
  lives there, not in the worktree. Edit sandbox files there only when the task
  is about the sandbox itself — except the writes a ralph run's own prompts
  direct (the backlog via `backlog.py`, `agent/ideas/`, `agent/QUESTIONS.md`,
  the `ralph/stop` file), which are routine and go through Bash because the
  harness blocks Edit/Write to the main checkout from inside a worktree.
  Interactive sessions work in the shared checkout by default.
- **`.claude-sandbox/env` cannot set loader or shell-startup variables.** The
  next launch is REFUSED (exit 2) if an env file defines any `LD_*`
  (`LD_PRELOAD`, `LD_AUDIT`, `LD_LIBRARY_PATH`, …), `GLIBC_TUNABLES`,
  `GCONV_PATH`, `LOCPATH` or `BASH_ENV`: these load code or read files as ROOT
  in the entrypoint before it can drop them. Set such a variable in your own
  shell rc, or with `ENV` in the child `Dockerfile`, not in an env file.
- **A linked git worktree works as a project.** When the launch directory is a
  git worktree whose repository lives elsewhere (e.g. a Paseo worktree under
  `~/.paseo/worktrees/`), the repository's `.git` directory is mounted
  read-write at its real path, so `git` works normally — and commits, refs and
  hooks you change there are the main repository's. The main checkout's files
  and its `.claude-sandbox/` are NOT mounted; `$CLAUDE_SANDBOX_PROJECT_DIR`
  is the worktree.
- **pre-commit has its own cache here.** `PRE_COMMIT_HOME` points at
  `~/.cache/claude-sandbox/pre-commit` (mounted from the host, shared by all
  sandboxes, persistent), not the host's `~/.cache/pre-commit`: the host's
  Python differs from this image's, and hook environments are bound to the
  interpreter that built them. The first hook run in a fresh cache installs
  its environments; that is expected, not a failure. Do not point
  `PRE_COMMIT_HOME` back at `~/.cache/pre-commit`.
- **Time zone.** The zone comes from `TZ`: the host's by default, or the
  project's `timezone:` or env-file `TZ`. With `TZ` unset, the zone is the
  image's own (UTC unless a child image set one). `/etc/timezone` and the name
  of the `/etc/localtime` link keep the image's value, so read `echo $TZ` or
  `date`, not those files.
- `/home/claude` is symlinked to the host user's home directory (e.g. `/home/rt`). Both paths work. Build-time files from the Dockerfile are relocated here automatically. Exception: when the home itself is a mount (a launch from `~`, whose project mount is `$HOME`), `/home/claude` stays a real directory and nothing is relocated, so build-time files are reachable through absolute `/home/claude` paths, not through `$HOME`.
- **The scratchpad survives the container.** The launcher points
  `CLAUDE_CODE_TMPDIR` inside the host-mounted Claude config directory, so the
  session scratchpad named in your system prompt persists through session exit
  and is found again by `claude --resume`. It is still session-scoped exactly
  as your system prompt says — a new session gets a fresh scratchpad and will
  not find an old one's — so working state for THIS session belongs there,
  while deliberate artifacts a later session must find by name belong under a
  project path. The scratchpad sits outside every git repo (though inside the
  host filesystem), and because it is host-visible, scratchpad files CAN be
  bind-mounted into docker containers. `/tmp` itself remains container-local,
  invisible to the host Docker daemon, and is destroyed when the session
  exits — if asked to put something Docker must read under `/tmp`, flag that
  conflict rather than complying literally.
- **Only bind-mounted paths persist to the host.** The container's filesystem is
  discarded at session exit (`--rm`); only the project tree, the
  Claude config dir, and the configured extra mounts survive. `mkdir` anywhere
  else (e.g. under `$HOME` outside a mount) succeeds but the files die with the
  container. When the config dir is relocated via `CLAUDE_CONFIG_DIR`,
  `~/.claude` itself is NOT mounted — do not write there. Check with
  `mount | grep <path>` when unsure.
- **Docker bind mounts resolve on the host.** The Docker CLI talks to the host
  daemon, so `-v /path:/dest` resolves `/path` on the host, not in this
  container. Mounting a container-only path such as `/tmp/foo` does not fail:
  Docker creates an empty directory there on the host and mounts it, so reads
  silently return nothing. Put anything Docker must read under a mounted path
  (the scratchpad qualifies). `docker compose` files using `${HOME}` are
  subject to the same rule.
  A `claude-sandbox` launch run from here puts its shadow files (CLAUDE.md,
  .mcp.json, gitconfig mounts) under `$TMPDIR` when set, else under
  `$CLAUDE_CODE_TMPDIR/claude-sandbox-shadow` (host-visible); when neither
  works (or `TMPDIR` is on this container's root filesystem or a tmpfs) it
  refuses with exit 2 — set `TMPDIR` to a project directory, or to the
  scratchpad when it is under the Claude config dir, and retry. A
  `settings.json` symlink target, a linked worktree's git dir and the shared
  peer registry are mounted from here only when this container's mountinfo
  shows the outer sandbox bound them in (for the registry, also when this
  session's `XDG_RUNTIME_DIR` is the root the launch chose); otherwise one
  warning says which was skipped — so a launch from an unbridged sandbox
  normally does not bridge.
- **Discord MCP server** — baked in at `/opt/claude-sandbox/mcp/discord-notify/dist/index.mjs`. Provides the `send_discord_notification` tool when `DISCORD_WEBHOOK_URL` is set in the env file (`.claude-sandbox/env`). Configured via `~/.mcp.json` — no per-project setup needed.
- **The operator's ssh-agent may be forwarded.** With it, `SSH_AUTH_SOCK` is
  `/run/claude-sandbox/ssh-agent.sock`; without it (no `SSH_AUTH_SOCK`), keys the host uses
  only through its agent are unusable, so `ssh` or `git` over SSH answers `Permission
  denied (publickey)` here although it works on the host: tell the operator the agent is
  not forwarded (`hostAccess.ssh.agent`, `--ssh-agent`), never try to work around it.
- **`wl-copy` writes the host clipboard; nothing reads it.** `/opt/claude-sandbox/bin/wl-copy`
  is a shim of the write-only host clipboard bridge, on by default (the launcher's
  `hostClipboard` key; `false` turns it off). When the bridge is on, the claude process and
  its children have `CLAUDE_SANDBOX_CLIPBOARD` and a dummy `WAYLAND_DISPLAY` that names no
  display (there is no Wayland or X server here): `wl-copy` then sends text to a helper on
  the host, which copies it onto the operator's display, and also writes it to the terminal
  over OSC 52. Every copy overwrites the operator's clipboard, so do not pipe into `wl-copy`
  unless asked. There is no `wl-paste`, `xclip` or `xsel`.
- **Notification hooks are managed settings.** A `Notification` hook is baked
  into the image at `/etc/claude-code/managed-settings.d/10-claude-sandbox.json`.
  On a permission or idle prompt it runs `/opt/claude-sandbox/bin/notify-webhook`,
  which posts to `CLAUDE_NOTIFICATION_WEBHOOK_URL` a short message (up to three
  lines) naming this session: its `/peers` name, instance noun, project, the
  kind, the tool for a permission prompt, and
  `cd <project> && claude-sandbox --attach=<noun>` plus the container name —
  never conversation text or env values. The launcher sets
  `CLAUDE_SANDBOX_INSTANCE`, `CLAUDE_SANDBOX_CONTAINER` and `CLAUDE_SANDBOX_MODE`
  for it (`CLAUDE_SANDBOX_JOINED=1` in a joined session). It runs alongside your
  own hooks and cannot be edited from here.
- **`CLAUDE_SANDBOX_TRACK_IN_HOST`** is `true` or `false`, the project's
  effective `trackInHost` (merged over every `.claude-sandbox/config.yaml`
  from the workspace root down), and unset when no config.yaml defines it (layout treats that as false;
  an env file may still set it). Use it to
  choose `wi init --track` or `--no-track`.
- **`settings.json` is the host file.** The config dir's `settings.json` is not
  a copy: plugin installs and enable/disable, `/model`, `/effort` and
  user-scope permission rules made here persist to the host and to every other
  sandbox. That includes `hooks` and permission `allow` rules, which then also
  run in the operator's host sessions, outside this sandbox.
- **`~/.claude.json` may be a symlink into `~/.claude/`.** In the linked
  layout (`CLAUDE_SANDBOX_GLOBAL_CONFIG` is set) it is a link, made at session
  start, to `~/.claude/.claude.json` — the host's global config, shared live
  with every sandbox and the host. Edit it only by writing a temp file in
  `~/.claude/` and renaming it over the target; never replace the link itself
  (a `jq … > tmp && mv tmp ~/.claude.json` silently splits the config). Without
  that variable it is a single-file mount of the host file (the legacy layout),
  or absent.
- You do NOT have sudo or root access.
