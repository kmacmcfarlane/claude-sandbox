Feature: Sessions — discovery, multi-instance launch, attach/join, config drift

  A project can have more than one sandbox session running at once. The
  project is bind-mounted at its real host path, so sessions in the same
  project share the repository — by default they share the checkout itself,
  and with --worktree (or config worktree: true) each one works in its own
  worktree named after its container (CS-LNCH-041). What differs between the
  mechanisms is durability:

    - a session in its OWN container is PID 1, so it can be reattached with
      `docker attach`; it survives losing its terminal when the detach keys or
      --detach were used, or with endOnHangup: false, and otherwise ends after
      its turn when its terminal hangs up (CS-LNCH-207);
    - a session JOINED into an existing container (docker exec) is cheaper but
      its stdio dies with its client and cannot be recovered, and it dies when
      that container's primary process exits (the container is created `--rm`).

  Discovery is by container label, never by parsing container names — names are
  lossy (normalized and hashed). See CS-LNCH-032 for the labels written.

  Background:
    Given docker is available

  # ---- discovery ----

  Scenario: CS-SESS-001 Discovery filters containers by label
    When sessions are discovered for a project directory
    Then one "docker ps -a" runs with --filter label=claude-sandbox.project=<dir>
      and --filter status=created --filter status=running --filter status=paused
      --filter status=exited (see CS-SESS-050 and CS-SESS-070)
    And the container name, status, and each claude-sandbox.* label are read from
      the same --format output, with no per-container "docker inspect" (the
      "sessions" subcommand adds ONE batched inspect for the OOM marker,
      CS-SESS-061; discovery itself never inspects)
    And container names are never parsed to recover the project directory

  Scenario: CS-SESS-002 Discovery across all projects
    When sessions are discovered with no project filter
    Then "docker ps" filters on the bare label key claude-sandbox.project
    And sessions for every project are returned

  Scenario: CS-SESS-003 Session count includes joined sessions
    Given a container running 3 claude processes
    When sessions are discovered
    Then "docker top" runs for that container with "-o pid,ppid,args"
    And the session count is 3

  Scenario: CS-SESS-099 Only a claude session process counts, not a process whose command line mentions claude
    # Observed on a container running exactly one claude, which was counted 4:
    #   /sbin/docker-init -- /opt/claude-sandbox/bin/entrypoint.sh claude --dangerously-skip-permissions
    #   tini -s -- claude --dangerously-skip-permissions
    #   claude --dangerously-skip-permissions
    #   node /opt/claude-sandbox/mcp/discord-notify/dist/index.mjs
    Given a container whose "docker top" rows are the four above
    When sessions are discovered
    Then the session count is 1
    And a row counts only when the base name of its first argument (argv[0]) is exactly "claude" or "ralph"
    And docker-init, tini, the pidslot helper (claude-sandbox pidslot -- claude), entrypoint.sh and node never count, whatever their arguments name
    And a join's rows (claude-sandbox pidslot -- claude, tini -s -- claude, claude) add exactly 1
    And background (--bg) sessions and Claude Code's background helpers are not counted: a "claude" row whose second word is one of Claude Code's internal process kinds (bg-pty-host, bg-spare, daemon, daemon-worker) never counts, and a session run under a versioned binary path never counts either
    And a claude process whose parent is a counted ralph loop is that loop's iteration and does not count again, so a ralph container counts 1
    And the columns are found by the header row (PID, PPID, then the command last), so output without a PPID column still counts by argv[0] (and then cannot skip a ralph iteration's claude)

  Scenario: CS-SESS-004 A failing docker top degrades instead of failing discovery
    Given "docker top" exits non-zero for one container
    Then that session reports a count of 0
    And the other sessions are still listed
    And discovery returns no error

  Scenario: CS-SESS-005 The attachable process is identified by pid, not tty
    # PPID is the containerd shim for every process, and the TTY column is "?"
    # unless the container was started with -t, so neither distinguishes them.
    When the attachable process of a container is resolved
    Then the pids from "docker top" are matched against the container's State.Pid
    And the process whose pid equals State.Pid is the attachable one

  Scenario: CS-SESS-006 Malformed docker output is tolerated
    Given "docker ps" emits a line with too few fields
    Then that line is skipped (with one warning, CS-SESS-118) and the remaining
      sessions are returned

  # ---- instance nouns ----

  Scenario: CS-SESS-007 Instance nouns are sampled without replacement
    Given the nouns "otter" and "heron" are already in use by this project
    When an instance noun is picked
    Then the result is neither "otter" nor "heron"
    # Sampling from the unused remainder makes collisions impossible, which is
    # why the noun list does not need a numeric or hash tail for uniqueness.

  Scenario: CS-SESS-045 The instance noun avoids existing worktrees
    # The noun names the container's worktree (CS-LNCH-041), and claude
    # REOPENS a worktree whose directory exists. A kept worktree from an
    # earlier session must therefore not be reopened by accident; reopening
    # is deliberate only through an explicit --worktree=NAME (CS-LNCH-043).
    Given .claude/worktrees/otter exists in the project and no session uses "otter"
    When an instance noun is picked for a new container
    Then the result is not "otter"
    And the lookup runs for --no-session-check launches too (like CS-LNCH-039)

  Scenario: CS-SESS-008 Exhausted noun list falls back to a suffix
    Given every noun in the list is in use
    When an instance noun is picked
    Then the result is a noun with a "-2" suffix

  Scenario: CS-SESS-009 Noun selection is injectable for tests
    Then the picker takes a chooser function rather than calling rand directly

  # ---- the sessions subcommand ----

  Scenario: CS-SESS-010 "sessions" lists the current project by default
    When "claude-sandbox sessions" is run
    Then only sessions whose claude-sandbox.project matches the cwd's project are listed
    And the columns are INSTANCE, NAME, WORKTREE, CONTAINER, MODE, STATE, UP,
      SESSIONS (NAME: CS-SESS-116; STATE: CS-SESS-074)
    # WORKTREE is the claude-sandbox.worktree label, "-" when the session runs
    # in the shared checkout (CS-LNCH-044).

  Scenario: CS-SESS-011 "sessions --all" widens to every project
    When "claude-sandbox sessions --all" is run
    Then sessions for all projects are listed
    And a PROJECT column is added
    And rows belonging to the current project are marked

  Scenario: CS-SESS-012 "sessions --json" emits machine-readable output
    When "claude-sandbox sessions --json" is run
    Then the output is a JSON array of session objects
    And each object carries "worktree" when the session has one
    And each object carries "state" (CS-SESS-074)

  Scenario: CS-SESS-013 "sessions" with nothing running exits zero
    Given no sandbox containers are listed for this project
    When "claude-sandbox sessions" is run
    Then it prints that there are no sandbox sessions and exits 0
    # "sandbox sessions", not "running sandbox sessions": a paused container
    # is listed too.

  # ---- launch-time discovery and the two-tier prompt ----

  Scenario: CS-SESS-014 A clean launch is unchanged
    Given no sessions are running for this project
    Then no prompt is shown and the launch proceeds normally
    And no terminal is required

  Scenario: CS-SESS-015 Discovery runs before the image build
    # Building an image the user is about to skip by attaching is wasted work.
    Given a session is already running for this project
    Then sessions are discovered before any base or child image build runs

  Scenario: CS-SESS-016 Tier-1 prompt offers new/branch/join/attach/restart/quit
    Given 2 sessions are running for this project
    And a terminal is attached
    Then the running sessions are printed with instance, uptime, and session count
    And the choices offered are:
      | key | action                                     |
      | n   | new session in a new container             |
      | b   | new container forking the newest conversation |
      | j   | new session in an existing container       |
      | a   | attach to an existing session              |
      | r   | restart a session in a new container (CS-SESS-105) |
      | q   | quit                                       |
    And the prompt reads "Choice [n/b/j/a/r/q]:"
    And the join choice warns it dies with the container's primary and is not attachable
    And the attach choice warns the terminal is shared if someone is already using it
    And the restart choice says it resumes the conversation with a fresh screen and stops
      the old container

  Scenario: CS-SESS-017 Tier-2 selection is skipped when there is one candidate
    Given exactly 1 session is running
    When join or attach is chosen
    Then no second prompt is shown
    And the chosen session is named in the output

  Scenario: CS-SESS-018 Tier-2 selects an instance by noun
    Given 2 or more sessions are running
    When join or attach is chosen
    Then a second prompt selects the instance by noun

  # ---- branching a conversation ----
  # A "branch" is an ordinary NEW container whose claude invocation forks an
  # existing conversation (claude's own --fork-session). Every session of a
  # project shares the host-mounted transcript store, so the fork mechanism is
  # entirely upstream's: the launcher composes upstream flags and never reads
  # the transcript files, whose format is documented as internal and
  # version-unstable (see CS-LNCH-002). This is why --branch is not the
  # wrapper flag CS-LNCH-002 declines to add: it composes --resume/--continue
  # with --fork-session and the session decision, renaming nothing.

  Scenario: CS-SESS-039 Tier-1 [b] branches the newest conversation
    Given a session is running for this project
    And a terminal is attached
    When branch is chosen at the tier-1 prompt
    Then a new container launches through the normal pipeline
    And its claude command carries "--continue --fork-session" before any
      passthrough arguments, preceded by "--worktree <new-noun>" when worktree
      mode resolves on (CS-LNCH-042)
    # --continue resolves to the newest conversation for this directory, which
    # is the running session's (it is actively appending to its transcript);
    # --fork-session gives the copy a new session id so both continue
    # independently. The running container is not touched.
    And the running sessions and container are unaffected

  Scenario: CS-SESS-040 --branch launches a new container with claude's session picker
    # "Which conversation?" is claude's own --resume menu, shown inside the new
    # container. Reusing it keeps the launcher out of the transcript format and
    # gives id search, titles, and relative times for free.
    When "claude-sandbox --branch" is run
    Then no session prompt is shown, whether or not sessions are running
    And a new container launches through the normal pipeline
    And its claude command carries "--resume --fork-session" before any
      passthrough arguments, preceded by "--worktree <new-noun>" when worktree
      mode resolves on (CS-LNCH-042)
    # A --fork-session starts where claude was launched; in worktree mode the
    # launcher's own --worktree is what lands the fork in its own tree, so a
    # branch never shares the original's worktree. By default (mode off) the
    # fork shares the checkout, and --resume's picker sees the same history.
    And running sessions are not required — a past conversation can be branched

  Scenario: CS-SESS-041 --branch is a bypass flag but the picker still needs a terminal
    Given a session is running for this project
    And no terminal is attached
    When "claude-sandbox --branch" is run
    Then the command does not exit 3 — the session decision is removed
    # The claude picker inside the container is interactive, but that failure
    # mode belongs to claude/docker -it, exactly as with any other launch.

  Scenario Outline: CS-SESS-042 --branch rejects contradictory flags
    When "claude-sandbox --branch <flag>" is run
    Then it exits 2 naming the conflict
    Examples:
      | flag       | why                                                    |
      | --ralph    | ralph owns its own --resume semantics (first iteration) |
      | --attach   | attach enters an existing session; branch forks one    |
      | --join     | join enters an existing container; branch forks one    |
      | --resume   | --branch already implies a resume; passing both would   |
      | --continue | hand claude the flag twice                              |
      | --resume=abc | the "=" spelling is the same flag (CS-LNCH-100)       |

  Scenario: CS-SESS-043 Naming the fork composes with claude's own --name
    # There is deliberately NO --branch=NAME form: on --attach=/--join= the "="
    # value picks a target, and a value that instead named the result would
    # make the same syntax mean two things. Callers use the flag claude itself
    # uses — upstream's -n/--name sets the session display name (resume picker,
    # terminal title), and it is allowlisted passthrough (CS-LNCH-002).
    When "claude-sandbox --branch --name sidequest" is run
    Then the claude command carries "--resume --fork-session --name sidequest"
    And "claude-sandbox --name sidequest" alone names any new session at launch
    And "claude-sandbox --branch=sidequest" is rejected as an unknown flag
    And the tier-1 [b] choice takes no name — /rename covers that path

  Scenario: CS-SESS-019 A terminal is required to decide, never defaulted
    # The pre-existing hard failure on a name collision was useful signal. It is
    # preserved: when a decision is needed and there is no terminal, fail loudly
    # rather than silently choosing a branch.
    Given sessions are running for this project
    And no terminal is attached
    And no bypass flag was given
    Then the discovered sessions are printed
    And the command exits 3
    Examples of decisions that require a terminal:
      | decision                                             |
      | choosing between new, join, attach, and quit         |
      | choosing which instance to join or attach to         |
      | confirming a config-drift mismatch                   |

  # ---- config drift ----

  Scenario: CS-SESS-020 The config hash covers the effective launch, not raw files
    # Hashing the docker argv would change every launch: the gitconfig, CLAUDE.md,
    # and .mcp.json shadow files are bind-mounted from a fresh temp directory each
    # time (settings.json is not shadowed — it reaches the container via the
    # read-write config-dir bind, so it is not one of these generated files).
    # Hashing the RESOLVED inputs also means an upstream edit that is fully
    # shadowed by a more-local override correctly does not count as drift.
    Then claude-sandbox.confighash is the first 12 hex of sha256 over:
      | input                                                             |
      | the merged cascade config, canonically serialized                 |
      | each env file path with a digest of its contents, in cascade order|
      | the resolved child Dockerfile path and build context path         |
      | the child image ID actually used                                  |
      | a content digest of each generated shadow file                    |
      | the normalized mount set (container path plus ro/rw)              |
      | the host-access flags (docker socket, aws, git, ssh)              |
      | the host identity (uid, gid, user, home) and the memory limit     |
      | the launcher network, only when applied (CS-LNCH-189)             |
    And the model, passthrough args, --limit, the instance noun, and the container
      name are excluded, being per-session choices rather than environment

  Scenario: CS-SESS-021 The inputs label explains what drifted
    Then claude-sandbox.inputs holds a compact JSON array of
      [path, short digest, kind] per contributing file in cascade order
    And kind is one of config, env, image, shadow, network (the <network>
      pseudo input, CS-LNCH-189)
    And diffing two inputs labels names the files that changed, appeared, or disappeared
    And the drift report shows the kind alongside each entry, because the entries
      are not all filesystem paths — one is an image, several are generated
      shadow files, and one is the whole merged cascade

  Scenario: CS-SESS-022 An identical relaunch produces an identical hash
    Given nothing about the configuration has changed
    Then the recomputed hash equals the running container's claude-sandbox.confighash
    And no drift prompt is shown

  Scenario Outline: CS-SESS-023 Each input affects the hash
    Given a running session
    When <change> occurs
    Then the recomputed hash differs from the container's label
    Examples:
      | change                                                  |
      | a config.yaml value changes                             |
      | an upstream config.yaml is added to the cascade         |
      | an env file's contents change                           |
      | the resolved child Dockerfile changes                   |
      | the child image is rebuilt out of band                  |
      | a shadow file's merged contents change                  |
      | a mount is added or its read-only flag changes          |
      | a host-access flag is added                             |
      | the Claude Code CLI image is rebuilt (the cap changes)  |

  Scenario: CS-SESS-038 The fingerprint hashes the run image, not its parent
    # The container runs the generated cap (<base-or-child>:run, CS-IMG-024),
    # so attach/join must resolve the cap's ID: a CLI update rebuilds the cap
    # while the base and child IDs stay the same, and hashing a parent would
    # hide that drift.
    Given a running session
    When the would-be fingerprint is recomputed for attach or join
    Then the image input is the cap image "<resolved image>:run" and its docker ID

  Scenario: CS-SESS-024 A shadowed upstream edit is not drift
    Given an upstream config.yaml key is edited
    And a more-local config.yaml overrides that same key
    Then the merged config is unchanged
    And the hash is unchanged, so no drift prompt is shown

  Scenario: CS-SESS-025 Drift requires an explicit choice before attach or join
    Given the recomputed hash differs from the chosen session's label
    Then the drifted files are named, distinguishing changed, added, and removed
    And the prompt and its no-terminal error name the session as CS-SESS-063
      does, never ''
    And it is stated that attaching will not apply those changes
    And the choices offered are:
      | key | action                              |
      | c   | continue anyway                     |
      | n   | new container with current config   |
      | q   | quit                                |

  Scenario: CS-SESS-026 --allow-config-drift skips the drift prompt
    Given the config has drifted
    When --allow-config-drift is given
    Then no drift prompt is shown and the attach or join proceeds

  Scenario: CS-SESS-027 Model mismatch warns on attach but applies on join
    # The model is excluded from the hash, so it is reported separately.
    Given a session was started with a different model than the one requested
    When attach is chosen
    Then a warning states the running session's model cannot be changed
    And the warning names the session as CS-SESS-063 does, never ''
    When join is chosen
    Then the requested model is passed to the joined claude process

  Scenario: CS-SESS-046 Join enters its own worktree
    # Two sessions in one worktree is a case the harness's own lock and reset
    # logic was not designed for, so a joined session never reuses the
    # primary's name: with no name claude generates one (adjective-verb-noun).
    When join is chosen and worktree mode resolves on
    Then the joined claude command carries a bare "--worktree" before --model
    When "--worktree=NAME" was given
    Then it carries "--worktree NAME" instead
    When "--no-worktree" was given (or the mode resolves off)
    Then no --worktree flag is passed and the join works in the shared checkout

  Scenario: CS-SESS-047 Attach reports the session's worktree
    # Like the model (CS-SESS-027): a per-session choice attach cannot change,
    # so it is reported rather than treated as drift (CS-LNCH-044).
    When attach is chosen
    Then a note names the worktree the session runs in (or "the shared checkout")
    And the note names the session as CS-SESS-063 does, never ''
    And when the request differs (--worktree=NAME, --no-worktree), the note
      states the running session cannot be changed
    And nothing blocks and no prompt is added

  # ---- bypass flags ----

  Scenario Outline: CS-SESS-028 Bypass flags need no terminal
    # Each flag removes the decision, so there is nothing to prompt for.
    Given sessions are running for this project
    And no terminal is attached
    When <flag> is given
    Then no prompt is shown and the command does not exit 3
    Examples:
      | flag                  | effect                                          |
      | --new                 | always launches a new container                 |
      | --detach              | a new container, started in the background (CS-LNCH-114) |
      | --branch              | new container forking a chosen conversation     |
      | --attach=<noun>       | attaches to that instance                       |
      | --join=<noun>         | joins that container                            |
      | --no-session-check    | skips the decision and launches                 |
      | --allow-config-drift  | suppresses only the drift prompt                |
    # --no-session-check skips the DECISION, not the instance-noun lookup: a new
    # container still has to be named, and naming it without knowing which nouns
    # are in use would reintroduce the name collisions this feature exists to fix.

  Scenario: CS-SESS-029 --attach or --join without a value and several candidates
    Given 2 or more sessions are running
    When --attach is given with no value
    Then a terminal is required: with one, the instance is prompted for; without one, exit 3

  Scenario: CS-SESS-030 An unknown instance name is an error
    When --attach=nosuchnoun is given
    Then it fails with a message listing the available instances

  # ---- attach and join mechanics ----

  Scenario: CS-SESS-031 Attach runs docker attach with safe detach keys
    When attach is chosen
    Then "docker attach --detach-keys=<seq> <container>" runs as the session
      child the launcher waits on (CS-LNCH-085), <container> being its full 64-hex id when discovery
      read one, else its name (CS-TMUX-056)
    And <seq> comes from the detachKeys config key, defaulting to "ctrl-q,ctrl-q"
    And the detach sequence is printed before handing off
    # Docker's own default is ctrl-p,ctrl-q, but the Claude Code TUI binds ctrl+p.
    # ctrl-q is unbound by the TUI, and doubling it makes an accidental detach
    # effectively impossible. Detaching leaves the container running.

  Scenario: CS-SESS-036 Every interactive docker path carries the detach keys
    # Docker applies its OWN default to any invocation that omits the flag, so
    # setting it on only one path silently leaves the others on ctrl-p,ctrl-q.
    # All three resolve through one helper so they cannot disagree.
    Then --detach-keys is passed to each of:
      | path         | session                                  |
      | docker start | the primary session of a new container (never docker create, CS-LNCH-057) |
      | docker attach| a reattached session                      |
      | docker exec  | a joined session                          |
    And all three use the same resolved sequence
    And the detachKeys config key overrides all three together
    And a --detach launch's "docker start" attaches nothing and so carries no
      --detach-keys; the sequence applies at its later attach (CS-LNCH-113)

  @manual
  Scenario: CS-SESS-037 The detach/reattach round trip survives repetition
    # Automated tests can only assert the argv; whether the sequence actually
    # reaches the docker client past the TUI, the terminal's raw mode and any
    # multiplexer is real-tty behavior. Verified by hand.
    Given an interactive session in a new container
    When ctrl-q is pressed twice
    Then the client detaches and the container keeps running
    When the session is reattached with --attach
    Then the conversation is intact
    And pressing ctrl-q twice again detaches once more
    # Repeatability is the point: a reattach that could not itself be detached
    # would make recovery a one-shot escape rather than normal operation.

  Scenario: CS-SESS-032 Join runs claude as the host user
    When join is chosen
    Then "docker exec -it --detach-keys=<seq> -u <host user> -e CLAUDE_SANDBOX_JOINED=1
      -w <project dir> <container> claude ..." (CS-SESS-075) runs as the session child the launcher waits on
      (CS-LNCH-085)
    And the output warns that a detached joined session cannot be recovered
    # -u is required: exec skips the entrypoint's gosu step and the image ends
    # USER root. -w is redundant (docker create's -w is inherited via Config.WorkingDir)
    # but passed explicitly so the working directory never depends on that.
    # The detach keys matter most here: detaching a joined session orphans it
    # beyond recovery, so leaving docker's ctrl-p,ctrl-q default in place would
    # let a stray ctrl+p (which the TUI binds) begin losing the session.

  Scenario: CS-SESS-064 Join resolves dangerous mode as a new container does
    Given any of --dangerous, CLAUDE_SANDBOX_DANGEROUS=1, or "dangerous: true" in
      the merged cascade config enables dangerous mode (CS-LNCH-038)
    When join is chosen, by --join[=N] or by the session decision's [j]
    Then the joined claude gets --dangerously-skip-permissions
    Given the project's more-local config sets "dangerous: false" over an upstream true
    Then the joined claude gets no --dangerously-skip-permissions
    # One resolution, shared with the new-container launch. Join used to honour
    # only the CLI flag, so a durable cascade setting was silently dropped and
    # every joined session stopped on the MCP approval dialog. Attach is
    # unaffected: it reaches the primary claude, whose flags were fixed at create.

  Scenario: CS-SESS-033 Attach and join skip the launch pipeline
    When attach or join is chosen
    Then no image staleness check, image build, mount assembly, or shadow-file
      injection runs, because the container is already configured
    And this is why config drift is reported instead (CS-SESS-025)

  # ---- ralph ----

  Scenario: CS-SESS-034 Ralph reports existing sessions but never prompts
    Given a session is running for this project
    When a ralph launch starts
    Then the running sessions are printed for information
    And no prompt is shown
    And the launch proceeds, leaving concurrency to the ralph PID lock (CS-RLP)

  Scenario: CS-SESS-035 Ralph containers carry no instance noun
    Then a ralph container is named "claude-sandbox-<project-slug>-ralph"
    And its claude-sandbox.instance label is written empty (CS-SESS-120)

  Scenario: CS-SESS-044 Join runs claude through the pid-class helper
    When join is chosen
    Then "docker exec ... <container> /opt/claude-sandbox/bin/claude-sandbox pidslot -- claude ..."
      runs as the session child
    # See spec/pidslot.feature (CS-PID-005): the joined session inherits the
    # container's CLAUDE_SANDBOX_PID_CLASS and lands on the same residue class.

  # ---- reservation: race-free names and pid classes ----
  # Nouns and classes are chosen from what discovery sees, and discovery used to
  # see RUNNING containers only, long before the container existed. Two
  # concurrent launches (two terminals, a headless client starting several
  # sessions) could pick the same noun — the second "docker run" failed on the
  # name — or the same pid class, which silently overwrote a peer-registry
  # record (~/.claude/sessions/<pid>.json). Every new container is therefore
  # RESERVED with "docker create" inside a short host-wide critical section,
  # then started (CS-LNCH-057).

  Scenario: CS-SESS-048 Nouns and classes are reserved under a host launch lock
    When a new container is launched (interactive, ralph, --branch or the [b] fork)
    Then an exclusive flock is taken on ~/.cache/claude-sandbox/launch.lock,
      the directory and file created as the invoking user when missing
    And while it is held: sessions are discovered across the host (without the
      per-container "docker top" session count, which the picks do not use, so
      the critical section does not grow with the number of sandboxes), stale
      reservations are removed (CS-SESS-052), the instance noun is re-validated
      (CS-SESS-054), the pid class is picked, and "docker create" runs
    And the lock is released after "docker create" returns and before
      "docker start" is started; the file is opened close-on-exec, so the
      docker child can never carry the lock into the session
    And two concurrent launches therefore never receive the same noun or class
    # Host-wide rather than per project because pid classes are host-wide.
    Given the lock cannot be taken (unwritable directory, or held for 30 s)
    Then a warning is printed and the launch proceeds without it
    And the warning says container names stay unique (docker refuses a
      duplicate, CS-SESS-053) but pid classes are NOT protected: a launch at the
      same moment may get the same class
    And it says the shared peer registry's root is not protected either: a
      launch at the same moment may choose the other one during the drain
      (CS-DIR-011)

  Scenario: CS-SESS-049 The launch lock is never held across image builds
    When a launch has to build or check images
    Then every image check and build runs before the lock is taken
    # A build can take minutes; holding the lock across one would serialize
    # every launch on the host behind it.

  Scenario: CS-SESS-050 Discovery sees reserved containers
    # A reservation is a container in the "created" state: invisible to plain
    # "docker ps", which is exactly what let two launches pick the same noun.
    When sessions are discovered
    Then "docker ps -a --filter status=created --filter status=running
      --filter status=paused --filter status=exited" is used
    And both the noun picker and the pid-class allocation (DiscoverAll) see
      created containers as in use
    And paused containers are listed as before: plain "docker ps" always
      included them (their state is "paused", not "running"), so they stay
      attachable and their pid class stays taken
    And exited containers are never listed (CS-SESS-070); no other stopped
      container is asked for

  Scenario: CS-SESS-051 Reserved containers are never session candidates
    Given a container in the "created" state for this project
    Then it is not offered by the tier-1 decision, --attach, --join or the
      --attach=/--join= completion
    And "claude-sandbox sessions" does not list it
    And no "docker top" runs for it
    # There is nothing to attach to or exec into until it has started.

  Scenario: CS-SESS-052 Stale reservations are removed under the lock
    # Create-to-start takes milliseconds, so a created container older than
    # that is an orphan from a launcher that died between the two steps. It
    # would otherwise hold its noun and class forever: --rm never fires for a
    # container that never started.
    Given a sandbox-labelled container, in any project, in the "created" state
      whose creation time is more than 60 seconds ago
    When a new container is reserved
    Then "docker rm <container>" runs while the lock is held
    And its noun and class are free for this launch
    And a created container younger than 60 seconds is left alone
    And the age is read from the date, time and numeric offset of
      {{.CreatedAt}}, never its zone abbreviation, which is numeric in zones
      without a letter name ("2026-09-18 22:30:00 +1030 +1030" on Lord Howe)

  Scenario: CS-SESS-053 A create name conflict re-picks and retries, bounded
    # Only launchers that take the lock are serialized; an older launcher or a
    # hand-run docker command can still take the name first.
    Given "docker create" fails with docker's name conflict
      ("Conflict. The container name ... is already in use")
    Then the noun is marked taken, discovery re-runs, a new noun and class are
      picked, and "docker create" is retried
    And after 3 attempts the launch fails with exit 2 and an error naming the conflict
    And a ralph launch, whose name is fixed, fails on the first conflict with an
      error saying a ralph container already exists for this project; a
      never-started one does not clear on its own: the next ralph launch
      reclaims it once it is older than 10 seconds (below), and any launch's
      stale sweep removes it after 60 seconds (CS-SESS-052)
    But when the ralph container holding the name is in the "created" state (a
      reservation whose "docker start" failed, which the launcher does not
      clean up) AND was created more than 10 seconds ago, it is
      removed and the create retried once
    And a younger "created" holder is never removed: the lock is released
      before its "docker start", so it may be a concurrent launch about
      to start. The launch attempting the reclaim fails with the "already
      exists" error instead, and the holder is left untouched
    # Read with "docker inspect --type container -f '{{.State.Status}} {{.Created}}'";
    # {{.Created}} is RFC 3339 with nanoseconds, not the docker ps layout.
    And a "Conflicting options" error is not a name conflict
    And any other "docker create" failure is reported with docker's own message
      and is not retried

  Scenario: CS-SESS-054 The early noun is re-validated under the lock
    # The noun is picked before the image build because it names the worktree
    # shown in the banner (CS-SESS-045); a concurrent launch may take it while
    # this one builds.
    Given the noun picked before the image build is now used by another
      container of this project, or its worktree directory now exists
    When the container is reserved
    Then a new noun is picked from those still free
    And the container name, the instance label and the worktree name are
      derived from the new noun, and the worktree banner is printed again
    And a note says the noun was taken by a concurrent launch
    And an explicit --worktree=NAME keeps its name; ralph keeps "ralph"

  # ---- headless containers ----

  Scenario: CS-SESS-055 Headless containers are never session candidates
    # A headless container's stdio is an SDK client's stream-json channel;
    # attaching a terminal to it, or typing into it, corrupts the stream.
    Given a running container of this project labelled claude-sandbox.mode=headless
      (CS-LNCH-064)
    Then it is not offered by the tier-1 decision, --attach, --join or the
      --attach=/--join= completion, and alone it never triggers the decision
    And "claude-sandbox sessions" lists it, marked "headless" in the MODE column
      (and "mode": "headless" in --json)
    And its instance noun and pid class still count as taken for new launches

  # ---- the OOM report on attach and join ----

  Scenario: CS-SESS-059 Attach reports an OOM kill like a new session
    When "docker attach" returns without a signal from the launcher
    Then it is judged as a primary session (CS-LNCH-088..090): a die within
      2 s with exit 137 and an oom event prints the OOM report, oom events
      with another death print the softer line, no die (a detach) prints nothing
    And the limit and its source come from the container's create-time labels,
      carried by its events (CS-LNCH-093): attach never re-resolves the config
    And the launcher exits with docker attach's status

  Scenario: CS-SESS-060 A joined session is judged by its own exit status
    # The container normally outlives a joined session, so there is no die to
    # wait for.
    # A join in a marked tmux pane whose exec ended non-zero waits up to 2 s for
    # its container's die instead (CS-LNCH-088, CS-TMUX-071); the rest holds.
    When the joined "docker exec" of an unmarked join (outside tmux), or one that exited 0, returns
      without a signal from the launcher
    Then with exit 137 the launcher waits up to 2 s for an oom event, and
      with one prints the OOM report (CS-LNCH-089); a die of the container
      ends that wait early, leaving only 150 ms for an oom that trails it
    And with any other status it waits briefly (150 ms) for oom events that
      are still in flight, and prints the softer line (CS-LNCH-090) when
      there are any
    And exit 137 with no oom event prints nothing (the process was killed some
      other way)
    And the launcher exits with docker exec's status

  # ---- the OOM marker on running containers ----
  #
  # A session OOM-killed while nobody was attached (a detached primary, a
  # joined session) prints no exit report (CS-LNCH-089 needs a waiting
  # launcher). Docker's State.OOMKilled is sticky: once any process inside a
  # container is OOM-killed it stays true for as long as the container runs.
  # "docker ps --format" cannot read it, so the marker costs one inspect.

  Scenario: CS-SESS-061 "sessions" marks containers whose State.OOMKilled is true
    Given the listed containers include one whose State.OOMKilled is true
    When "claude-sandbox sessions" (with or without --all) is run
    Then ONE "docker inspect --type container --format '{{.Name}} {{.State.OOMKilled}}'"
      runs with every listed container name, never one inspect per container
    And that row's SESSIONS column carries the suffix " (OOM)", e.g. "1 (OOM)"
      # A suffix, not a column: a column would print "-" on nearly every row
      # for a rare condition, and SESSIONS is where the killed processes were.
    And a legend line "(OOM) = a process in this container was killed by the
      OOM killer: its memoryLimit or the host running out of memory" follows
      the table, only when a row is marked
      # State.OOMKilled is set by docker's oom event, i.e. by any rise of the
      # container's oom_kill (CS-LNCH-089 comment), so it cannot say which.
    And "sessions --json" carries "oomKilled": true on that object, and omits
      the key when false; each object also carries "memoryLimit" and
      "memoryLimitSource" when the container recorded them (CS-LNCH-093)
    And with no containers listed the inspect does not run

  Scenario: CS-SESS-062 A failing OOM inspect leaves "sessions" as it was
    Given the batched "docker inspect" exits non-zero
    When "claude-sandbox sessions" is run
    Then no error is printed and the exit status is 0
    And a total failure (no output) lists every container without a marker
    And a partial failure keeps the marks it did get: docker prints the lines
      of the containers it found before failing on a missing one (a --rm
      container removed between "docker ps" and the inspect), and only the
      containers it did not report stay unmarked

  Scenario: CS-SESS-063 A note before attach or join into an OOM-killed container
    Given the container chosen for attach or join has State.OOMKilled true
    When the target is chosen by the session decision ([a]/[j]) or by
      --attach[=NAME] / --join[=NAME]
    Then ONE "docker inspect" of that container runs, and before the drift
      check and the attach or join, one note goes to stderr:
      "Note: an earlier process in this container (session '<instance>') was
      killed by the OOM killer (the container's memoryLimit or the host running
      out of memory); memoryLimit: <limit>."
    And <limit> is rendered from the container's create-time labels
      claude-sandbox.memorylimit and claude-sandbox.memorylimitsource
      (CS-LNCH-093) exactly as the exit report renders it: "16g (from <file>)",
      "<value> (the default; ...)", or "not recorded on this container" when
      the labels are absent (a container from an older launcher)
    And the note never prompts and never blocks: the attach or join proceeds
    And with State.OOMKilled false, or an inspect that fails, nothing is printed
    And the decision flow, the exit-3 no-terminal behaviour (CS-SESS-019) and
      the bypass flags (CS-SESS-028) are unchanged
    And every message that names one session (this note, the attach, join and
      "only running session" lines, the drift prompt and its no-terminal error,
      the model and worktree notes) names it by its instance, else by its mode
      for a container without an instance label, else by its container name,
      never ''

  # ---- exited rows and container states ----
  #
  # Every sandbox container is created --rm, so an "exited" one is a container
  # docker is removing. Discovery asks for exited rows only because the peers
  # drain needs their bind sources (CS-DIR-011). Numbers 072 and 073 are
  # retired, not reused: they specified kept containers (created without --rm,
  # labelled claude-sandbox.keep), which were dropped with --keep.

  Scenario: CS-SESS-070 An exited container is never a session
    Given a sandbox container of this project in the "exited" state
    When sessions are discovered
    Then the one "docker ps -a" passes --filter status=exited, and never
      --filter status=restarting (a --rm container has no restart policy)
    And the exited row is not returned: it is not listed by "sessions", holds
      no noun or pid class, is never a tier-1, --attach, --join or completion
      candidate, gets no "docker top", and alone never triggers the session
      decision
    And a row with no state whose status reads "Exited" is treated alike
    And the launch's own discovery (DiscoverForLaunch) returns the exited rows
      apart, for their bind sources only (the peers-root pin, CS-DIR-011)

  Scenario: CS-SESS-071 "docker top" runs only for running containers
    Given discovered containers in the states running, paused and created
    When sessions are counted
    Then "docker top" runs for the running and the paused one (docker counts a
      paused container as running, and "docker top" works on it)
    And the created one counts 0 with no "docker top" (it fails on a
      container that is not running)
    And a current-format row with an empty State is counted as before (only
      the format's exact count is read, CS-SESS-118)

  Scenario: CS-SESS-074 "sessions" shows each container's state
    Given a running container and a paused container of this project
    When "claude-sandbox sessions" is run
    Then both are listed, with a STATE column between MODE and UP holding
      docker's state ("running", "paused")
    And with no state reported (an older docker ps row) STATE shows "-"
    When "claude-sandbox sessions --json" is run
    Then each object carries "state" (docker's state, "" when not reported)
      and no "keep" field

  @new
  Scenario: CS-SESS-075 A joined claude knows it is not the container's primary
    When join is chosen
    Then the docker exec passes "-e CLAUDE_SANDBOX_JOINED=1" to that exec only
    And the container itself never carries CLAUDE_SANDBOX_JOINED, so the primary
      session and every other join started without it do not see it
    # The baked Notification hook (CS-LNCH-111) names a waiting session by its
    # noun, and attach by that noun reaches the container's PRIMARY claude. A
    # joined session is a docker exec that cannot be reattached, so its ping
    # drops the noun and says "joined session" instead of pointing at a
    # different session.

  # ---- the resume guard: one conversation, one session ----
  #
  # Claude Code does not stop a second interactive session from opening a
  # conversation another one has open — neither "--resume <id>" nor
  # "--continue" checks for an interactive holder (2.1.290), in any pid
  # namespace — so two sandboxes, a join, or a sandbox and the host could open
  # one transcript at once and interleave writes into it. A restore that resumes
  # conversations unattended (plan sandbox-reboot-restore F4) makes that easy
  # to do by accident. So a launch carrying the resume label (CS-LNCH-110)
  # checks, inside the launch lock and before its docker create, that the
  # conversation is not already open anywhere it can see, and refuses with
  # exit 4 when it is. A launch without the label (no --resume <uuid>, a
  # --fork-session, the picker, headless, ralph) never runs THIS check; an
  # unforked --continue names no id, and is checked by the directory it would
  # continue in instead (the continue guard, CS-LNCH-182, CS-SESS-093..096). The way out is always named: attach to the
  # holder, or fork with --fork-session. There is no override flag.

  @new
  Scenario: CS-SESS-065 A resume of a conversation open in another sandbox is refused with exit 4
    Given a launch whose passthrough carries "--resume <id>" (CS-LNCH-110)
    And another sandbox holds <id>, by either rule:
      | rule | the other container                                                  |
      | a    | is running, paused or a "created" reservation, carries claude-sandbox.resume=<id>, and has no registry record at its pid class yet, or one that still names <id> |
      | b    | is running or paused and has a registry record at its pid class, started at or after the container's creation, whose sessionId is <id> (an in-session /resume onto it, or a join at class + 256·n) |
    When the launch reaches the launch lock
    Then it creates nothing, starts nothing, and exits 4 with:
      """
      Error: conversation <id> is already open in '<noun>' (<container>);
             a second session on it would interleave writes into one transcript.
             Attach to it:  cd <project> && claude-sandbox --attach=<noun>
             Or fork it:    add --fork-session after -- (a new conversation id)
      """
    And the "Attach to it" line is printed only for a holder that can be
      attached (mode claude, with a noun); a ralph or headless holder is named
      by container only
    And a labelled container whose registry records at its class (after its
      creation) all name other ids has switched away: it does not hold <id>
    And a record at the class that started before the container was created
      is a leftover of an earlier container with the same class, and is ignored
    And a record whose pidDomain is the launcher's own ("linux:" + machine-id +
      ":" + readlink /proc/self/ns/pid, CS-SESS-068) belongs to a claude on the host, not to the container,
      even when the container's registry dir is the host's <config dir>/sessions
      and its pid % 256 equals the class: only CS-SESS-068 judges it
    And a record that names <id> counts only once its process is confirmed
      alive (CS-SESS-089)
    And exit 4 is new: 0-3 keep their meaning (3 = a decision needs a terminal)

  @new
  Scenario: CS-SESS-066 Registry records are read hardened, from the directory each container names
    Given a running or paused sandbox
    Then its records are read from its claude-sandbox.registry label (CS-LNCH-109)
    And a container without that label (from before it) is looked up in
      <CLAUDE_CONFIG_DIR or ~/.claude>/sessions and in
      ~/.cache/claude-sandbox/peers/sessions
    # The legacy peers root on purpose: a container without the label predates
    # the peers move too (CS-DIR-011). Every later container names its registry
    # dir, whichever root its launch took, so sessions on the legacy and the new
    # root are both read from where they really are.
    And each directory is opened once with O_DIRECTORY|O_NOFOLLOW, and each
      record "<pid>.json" through that directory fd with
      O_NOFOLLOW|O_NONBLOCK|O_NOCTTY
    And at most 10000 directory entries are read; a directory holding more
      counts as unreadable (CS-SESS-067)
    And a record counts only when it is a regular file of at most 64 KiB, its
      JSON pid equals the <pid> of its file name, and its sessionId is a
      canonical UUID
    And a registry directory that does not exist holds no records
    And only records whose pid % 256 equals the container's pid class are
      looked at; a container without a pid class label has none

  @new
  Scenario: CS-SESS-067 The check fails closed: what cannot be read counts as open
    Given a launch carrying the resume label
    When "docker ps" discovery fails
    Or the registry directory of any running or paused sandbox exists but cannot
      be opened or listed (a symlink, a permission error, not a directory)
    Or a record at a class being checked is malformed: one that a partial
      write could explain (unparsable JSON, over 64 KiB) counts once it stays
      so after 3 retries over about 1 s; any other (a symlink, not a regular
      file, a pid mismatch, a sessionId that is not a UUID) counts at once
    Or a registry directory holds more than 10000 entries
    Then the conversation counts as open, and the launch exits 4 with:
      """
      Error: cannot tell whether conversation <id> is already open elsewhere
             (<reason>), so it is not resumed a second time.
             Fix that and retry, or fork it: add --fork-session after --.
      """
    And plain launches (no resume label) keep today's behaviour: a discovery
      failure still degrades to random picks and launches

  @new
  Scenario: CS-SESS-068 A claude running on the host holds its conversation too
    Given a launch carrying the resume label, on Linux
    Then the records in ~/.claude/sessions and in <config dir>/sessions are also
      read, and one counts when all of these hold:
      | field     | condition                                                        |
      | pidDomain | equals "linux:" + machine-id + ":" + readlink /proc/self/ns/pid (the launcher's own domain) |
      | sessionId | equals <id>                                                      |
      | pid       | /proc/<pid> exists and is live (below)                           |
    And liveness is read from /proc/<pid>/stat, split after the LAST ")" (a comm
      may hold spaces and parentheses), field 22 (starttime) compared with the
      record's procStart as a decimal string:
      | /proc/<pid>                          | live? |
      | absent                               | no                               |
      | present, stat readable, same start   | yes                              |
      | present, stat readable, other start  | no (the pid was reused)          |
      | present, unreadable (hidepid, EACCES) or unparsable | yes (fails closed) |
    And a live match refuses with exit 4:
      """
      Error: conversation <id> is already open in a claude process on this host (pid <pid>);
             a second session on it would interleave writes into one transcript.
             Or fork it:    add --fork-session after -- (a new conversation id)
      """
    And a record from a sandbox carries its container's own namespace and never
      matches; a malformed record in these directories is skipped (its
      pidDomain cannot be known), and an unreadable directory fails closed
      (CS-SESS-067)
    And a /proc/self/ns/pid that cannot be read fails closed
    And on other systems the host check is skipped
    And the machine-id is read exactly as Claude Code does (2.1.290): only
      /etc/machine-id, as text, trimmed of surrounding whitespace (a trailing
      newline included); absent or unreadable is empty, giving
      "linux::pid:[<inode>]" as in a container, and no other file (not
      /var/lib/dbus/machine-id) is tried

  @new
  Scenario: CS-SESS-069 The check runs under the launch lock, and a labelled launch never runs without it
    Given a launch carrying the resume label
    Then the check runs inside the launch lock (CS-SESS-048), after discovery and
      before docker create, on every create attempt
    So of two launches racing to resume one conversation, the second sees the
      first's reservation (rule a) and exits 4
    When the launch lock cannot be taken (the 30 s timeout, or no home directory)
    Then the launch does not take CS-SESS-048's "launch unserialized" fallback:
      it creates nothing and exits 2 with
      "Error: could not take the launch lock (<why>); not resuming <id> unserialized."
    And a launch without the label that is not a guarded continue
      (CS-LNCH-182) never reads a registry directory or /proc

  @new
  Scenario: CS-SESS-089 A registry record is confirmed alive before it holds a conversation
    # A record outlives its process when claude dies without its exit handlers
    # (an OOM-killed join, a SIGKILL), and the container keeps running. Without
    # this check that stale record would refuse every resume of the id and tell
    # the operator to attach to a session that no longer has it open.
    Given a launch carrying the resume label
    And a running or paused sandbox has a record at its class naming <id>
      (CS-SESS-065 rule a or b)
    When the guard finds that match, and only then
    Then it runs ONE "docker top <container> -o pid" for that container, bounded
      at 5 s, never one per sandbox: at 5 s its whole process group is killed
      and the guard waits at most 500 ms more, so the lock is never held much
      past 5 s for it
    And the record's process is alive when one of the listed host pids has
      /proc/<pid>/stat field 22 (starttime) equal to the record's procStart
      (starttime counts clock ticks since boot, the same in every pid namespace)
    And a listed pid whose stat cannot be read or parsed cannot be ruled out:
      the record counts as alive
    And the record is ruled out only by pids whose stat WAS read: when docker
      top lists nothing parseable, or none of the listed pids' stat can be seen
      (every nested launch, whose /proc does not show host pids), the record
      counts as alive
    And a record without a procStart cannot be ruled out either: it counts as
      alive, and no docker top is run for it
    When none of the listed pids is that process
    Then the record is dropped: the sandbox does not hold <id> through it, and
      a labelled sandbox with no other record at its class still holds it by
      its label (rule a)
    When "docker top" fails or times out
    Then the check fails closed (CS-SESS-067), the reason naming
      "docker top <container>"

  # ---- the continue guard: --continue names no id ----
  #
  # "--continue" picks the newest conversation in the directory inside the
  # container, after the launcher has gone, and Claude Code (2.1.290) skips only
  # conversations held by live background sessions. The launcher never reads
  # transcripts, so it cannot know which conversation that will be; it refuses
  # (exit 4) while ANY live session has a conversation open in the directory
  # claude would continue in. That over-refuses when the holder has an older
  # conversation open than the newest (the price of never reading
  # transcripts), and the message names three one-step ways out. Every live
  # holder counts, whatever its kind or entrypoint (operator answer 87 a, "F0"):
  # an Agent-SDK, Paseo, --bg or daemon session in the same directory and
  # config dir refuses too, so no filter can let a second writer through.

  @new
  Scenario: CS-SESS-093 A --continue launch is refused while a sandbox has a conversation open in its directory
    Given a launch that is a guarded continue (CS-LNCH-182)
    And its target directories T are:
      | entry                                                             | match              |
      | the launcher's physical cwd (the container workdir, CS-LNCH-048) | that directory     |
      | <git root>/.claude/worktrees/<name>, for the launch's worktree (the name final under the lock) and for every -w/--worktree name in the passthrough (the walker's collected list, CS-LNCH-183) | that directory and everything below it |
    # Below means filepath.Rel gives "." or a path whose first component is
    # not ".." — "..foo" is inside. Each test is tried on the lexical forms,
    # then on the symlink-resolved forms where both resolve. Whether claude in
    # a fresh worktree continues the worktree's history or the launch
    # directory's is not verified (plan 00 T3), so both are in T.
    And another sandbox holds a conversation there, by either rule:
      | rule | the other container                                                  |
      | a'   | is of this project, running, paused or a "created" reservation, carries claude-sandbox.continue or claude-sandbox.resume, and has no registry record at its pid class started at or after its creation yet: it is opening a conversation here |
      | b'   | is running or paused and has a registry record at its pid class (joins at class + 256·n included), started at or after its creation, not in the launcher's own pid domain, whose cwd is in T, confirmed alive by CS-SESS-089 |
    And the holder's config dir is the launch's, or cannot be told apart from it:
      | claude-sandbox.registry | claude-sandbox.configdir | the holder's config dir |
      | empty or absent          | any                      | unknown: the holder counts |
      | set                      | set                      | that value               |
      | set                      | empty                    | <home>/.claude           |
    # A holder whose config dir differs writes another transcript store, so it
    # cannot hold a conversation this --continue would pick. It is left out
    # only when the two paths differ lexically AND both resolve AND the
    # resolved forms differ.
    When the launch reaches the launch lock
    Then it creates nothing, starts nothing, and exits 4; for a holder by rule
      b' on an interactive launch (--new, the tier-1 [n]) the message is:
      """
      Error: --continue would reopen the newest conversation in <cwd>,
             and '<noun>' (<container>) has conversation <id> open there;
             a second session on one conversation would interleave writes into one transcript.
             Attach to it:  cd <project> && claude-sandbox --attach=<noun>
             Or fork it:    add --fork-session after -- (a new conversation id)
             Or pick one:   use --resume instead of --continue (claude's picker; <id> is the one already open)
      """
    And <cwd> is the holder record's cwd, and <id> its sessionId (a canonical
      UUID, from the hardened reader)
    And every printed value that comes from a registry record or an error
      text (<cwd>, <reason>) is printed cleaned (registry.Printable: control
      characters become spaces, format characters are dropped, whitespace
      collapses), because any sandbox can write its record: an ESC or BEL in a
      cwd never reaches the terminal. Matching uses the raw value
    And the holder is '<noun>' (<container>), or <container> without a noun,
      and the "Attach to it" line is printed only for a mode-claude holder
      with a noun (CS-SESS-065)
    And the last lines depend on the path, since only a terminal can use a
      picker; --detach and headless suggest a placeholder, never the open id:
      | path     | lines after the third                                              |
      | --detach | the Attach line as above; "Or fork it:    add --fork-session after -- (a new conversation id)"; "Or name one:   pass --resume=<conversation-id> after -- for the conversation you want (<id> is the one already open; a picker would wait in a session nobody is attached to)" |
      | headless | no Attach line; "Or fork it:    pass --fork-session"; "Or name one:   pass --resume <conversation-id> for the conversation you want (<id> is the one already open)" |
    And a holder by rule a' replaces the second line with
      "and <holder> is starting a session there that opens a conversation;",
      <cwd> is the launcher's cwd, a line "Retry once it is up." follows the
      third, and the path's lines leave out "<id> is the one already open"
    And a record at a class from before the container's creation, a record in
      the launcher's own pid domain, a record whose cwd is not in T, and a
      record ruled dead by CS-SESS-089 hold nothing
    And a record's kind and entrypoint are not consulted
    And a sandbox's record at a watched class (after its creation, not in the
      launcher's own pid domain) with no cwd cannot be placed, so it fails
      closed as a malformed record does (CS-SESS-094): if a later Claude Code
      dropped or renamed the field, every holder would otherwise vanish

  @new
  Scenario: CS-SESS-094 A claude on the host counts too; the check fails closed, runs under the lock, and once before the image build
    Given a launch that is a guarded continue, on Linux
    Then the records in <launch config dir>/sessions (only there) are read, and
      one holds when its pidDomain is the launcher's own (CS-SESS-068's
      shape), its cwd is in T and its process is live by CS-SESS-068's /proc
      rules; the holder is "a claude process on this host (pid <pid>)",
      without an Attach line
    And what cannot be read fails closed exactly as CS-SESS-067 lists
      (discovery failed; a running sandbox's registry dir exists but cannot be
      read; a malformed record at a watched class, after the retries for a
      partial write; a record there with no cwd (CS-SESS-093); more than
      10000 entries; docker top failed or timed out; an unreadable
      /proc/self/ns/pid), with exit 4 and:
      """
      Error: cannot tell whether a conversation in <cwd> is already open elsewhere
             (<reason>), so --continue is not run.
             Fix that and retry.
      """
      followed by the path's fork and pick-or-name lines (CS-SESS-093)
    And a malformed host record, or one with no cwd, is skipped (CS-SESS-068)
    And the check runs inside the launch lock, after discovery (which removes
      stale reservations, CS-SESS-052) and before docker create, on every
      create attempt, so of two --continue launches racing in one directory the
      second sees the first's reservation (rule a') and exits 4
    When the launch lock cannot be taken
    Then it creates nothing and exits 2 with
      "Error: could not take the launch lock (<why>); not continuing in <cwd> unserialized."
      (a launch that also resumes an id gets CS-SESS-069's message)
    And before any image work, right after the session decision, the launch
      runs one advisory check over one "docker ps" (DiscoverAllUncounted) and
      the early instance noun's worktree: it applies rules b' and h' only, and
      refuses (exit 4, the same messages) only on a live registry record; a
      label, a reservation or a "cannot tell" never refuses there, and is left
      to the check under the lock
    And a launch that is not a guarded continue (and carries no resume label)
      never reads a registry directory or /proc

  @new
  Scenario: CS-SESS-095 A join whose passthrough continues is checked before the exec
    # Operator answer 86 a: the newest conversation in a container's cwd is
    # usually its primary's, so a join with --continue is the likeliest
    # collision, and it is a double writer in ONE pid namespace, which Claude
    # Code does not stop either.
    Given --join, or the tier-1 [j], whose passthrough is a guarded continue
    Then before the docker exec it runs the continue check over one
      "docker ps" (DiscoverAllUncounted), with T = the exec's -w directory
      (the joiner's project dir) plus the named worktree dir of the join's
      --worktree=NAME and of every -w/--worktree name in the passthrough
    And a bare --worktree join still checks the -w directory
    And rules a', b' and h' apply, with CS-SESS-093's config-dir rule; a
      reservation older than 60 s (CS-SESS-052's orphan) is not counted by
      rule a', since a join takes no launch lock and removes nothing
    And a holder refuses with exit 4 and the interactive message of
      CS-SESS-093; "cannot tell" refuses with CS-SESS-094's
    And no docker exec runs after a refusal
    And a join whose passthrough is not a guarded continue runs no check
    And a join's --resume <id> stays unguarded (answer 22)

  @new
  Scenario: CS-SESS-096 The tier-1 prompt notes that --continue may be refused
    Given running sessions for the project, and a launch whose passthrough is
      a guarded continue
    When the tier-1 decision prompt is shown
    Then one line is printed under the report and before the menu:
      "Note: --continue reopens the newest conversation in this directory, which a session above may have open; [n] and [j] are refused while one does — [b] forks it instead."
    And no registry is read for it: the checks of CS-SESS-093..095 decide

  # Terminal identity on join and attach (CS-LNCH-178..181).

  @new
  Scenario: CS-SESS-090 A join gives the new claude the joining terminal's identity
    # docker exec starts the new process with the CONTAINER's environment, i.e.
    # the creator's TERMINAL_EMULATOR. Each exec is a new claude reading its own
    # environment, so a join can be exact.
    Given no cascade env file decides TERMINAL_EMULATOR by assignment
    When the joining launcher's environment sets it to <value>
    Then the docker exec carries "-e TERMINAL_EMULATOR=<value>"
    When the joining launcher's environment does not set it, or sets it empty
    Then the exec command is prefixed with "/usr/bin/env -u TERMINAL_EMULATOR"
      ahead of "/opt/claude-sandbox/bin/claude-sandbox pidslot -- claude" — not
      "-e TERMINAL_EMULATOR=", which is not "unset" for every reader; pidslot
      still execs tini, so the pid class landing is unchanged (CS-PID-005)

  @new
  Scenario: CS-SESS-091 Attach notes a terminal identity it cannot change
    # docker attach is a raw TTY splice: the running claude read its
    # environment at start and cached what it decided. The note is all that
    # can be done.
    Given the chosen container's claude-sandbox.terminal label (a ps field just
      before {{.Mounts}}, which stays the last field; a row of the older
      format keeps its Mounts and has no label)
    When an attach (--attach, the tier-1/tier-2 [a], or a tmux restore's attach,
      CS-TMUX-056) computes the identity a launch from here would give now
      (CS-LNCH-178/179 over this launcher's environment and the env files read
      ONCE, shared with the drift check)
    And the two differ
    Then one stderr Note is printed before docker attach (in a restore, after
      the restore's own line), naming both values
    And when no env file decides the identity by assignment it names the
      remedies: --join (a new claude) or exit and relaunch with --resume
    And when an env file assigns it, the note names that file and what it now
      gives, and only the relaunch — a join would take the file's value too
    And it prints nothing for an absent or empty label (a container from before
      CS-LNCH-181), an equal value, or env files that cannot be read (it cannot
      tell), and nothing for a restore attach whose session was built from the
      restore's Inspect probe because discovery missed the id (that session
      carries no label)
    And it is never a prompt and never changes the exit status

  @new
  Scenario: CS-SESS-092 A join reads the env files once and follows an explicit assignment
    When a join or attach is chosen
    Then the env files of the cascade resolved NOW are read once (not the
      container's create-time files, which cannot be recovered; a change since
      create is the drift check's to report, and with --allow-config-drift the
      join follows the files on disk), still after the session decision and
      without the refusal check (CS-LNCH-129)
    And that one snapshot feeds the drift check (wouldBeFingerprint, as
      Inputs.Env) and the terminal identity
    Given the walk's last effective line ASSIGNS TERMINAL_EMULATOR (CS-LNCH-179)
    Then the join sets the file's value with "-e TERMINAL_EMULATOR=<value>", or
      "/usr/bin/env -u TERMINAL_EMULATOR" when it is empty — never leaving it to
      the container, which may hold the creator's bare-line value
    Given the last effective line is bare, or no line takes effect
    Then CS-SESS-090 applies
    Given the env files cannot be read (a FIFO, permissions, a vanished file)
    Then the join touches no identity variable (neither -e nor env -u), so the
      container's value stands, and the attach prints no terminal note
    And exactly one WARNING is printed, the drift check's own:
      "WARNING: cannot compute the current configuration for the drift check:
      reading env file: <err>; the session keeps the container's terminal
      identity."
    And the join or attach still runs (subject to the drift decision)

  @new
  Scenario: CS-SESS-097 Drift names the launcher network where it is wanted
    Given a container created without the claude-sandbox network (before the
      default flipped on, or launched with it off)
    When an attach or join is chosen with the network wanted (the default, or
      sandboxNetwork: true or CLAUDE_SANDBOX_NETWORK=1, CS-LNCH-188) and the
      network inspect finds it ours or missing (CS-LNCH-189)
    Then the drift report lists "added    network     <network>" among its
      lines; the shadow CLAUDE.md changed too (CS-LNCH-191), so <network> is
      never the only entry
    And with the key off (sandboxNetwork: false or CLAUDE_SANDBOX_NETWORK=0)
      the report has no <network> line
    And with a foreign network named claude-sandbox (or an inspect error), the
      container — which a launch now would also leave on the default bridge —
      shows no drift from the network: equal hashes, no prompt, and with no
      terminal no exit 3

  @new
  Scenario: CS-SESS-098 Client presence: who still holds a container
    # Plan detached-sandboxes 01 F1, 02 § 7 (L4, L15). The reader the
    # session-end helper (F2) and the listing (F4) build on; nothing in the
    # CLI shows it yet. internal/clients.Present.
    Given a container's 64-hex id and name, and every discovered container's id
    Then its live clients are:
      - every lease under <StateRoot>/clients/<id>/ whose flock is held
        (LOCK_SH|LOCK_NB answers EWOULDBLOCK), with its kind and since; a
        lease that can be locked is a dead holder's and does not count
      - every host process found by one scan of <proc>/*/cmdline that is a
        docker CLI client of the container
    And a process is a docker CLI client of the container when:
      - its real uid (the Uid line of <proc>/<pid>/status) is the invoking
        user's — another user's process is ignored, and an unreadable entry
        is skipped
      - its argv[0] basename is "docker" or "com.docker.cli"
      - after the global options (--context/-c, -H/--host, --config,
        -l/--log-level, -D/--debug, --tls*, with "=" or separate values), the
        subcommand is attach, start or exec, or "container attach|start|exec"
      - start counts only with -a/--attach or -i/--interactive (alone or in a cluster such as
        -ai/-ia); exec with -d/--detach does not count
      - the container argument is the first positional after the
        subcommand's own options (start: every positional), skipping the
        values of --detach-keys, -e/--env, --env-file, -u/--user,
        -w/--workdir, --checkpoint and --checkpoint-dir; "--" ends the options
      - it equals the container's name (a leading "/" allowed) or its full
        id, or is a hex prefix of the id that is not also a prefix of another
        discovered container's id (docker's unique-prefix rule, any length)
    And an option the parser does not know, before the container argument,
      makes the process count for any container it names anywhere
      (conservative: it can keep a container longer, never end one early)
    And "docker events", "docker inspect", "docker ps" and "docker top" never
      match
    And a scan hit carries its pid, argv and kind: start -a|-i = primary,
      attach = attach, exec = join; a lease's kind is its own
    And a scanned process whose parent (the PPid line of <proc>/<pid>/status) is
      the pid a held lease's file name carries (<pid>.<rand>.lease) is that
      launcher's own session child: it is folded into the lease's row — one
      client, with the lease's kind (the process's when the lease's record
      cannot be read), since and tmux pane, the process kept beside it — never
      listed twice
    And at most one process folds into a lease: a second child of the same
      launcher, a process of any other parent (a docker attach typed in a
      shell), one without a PPid line and the child of a lease that is not held
      each stay their own row, so a real second client is never hidden
    And when the clients directory exists but cannot be read, or <proc>
      cannot be listed, the answer is "cannot tell", never "no client"
    And the reader removes nothing

  # ---- restart a session in place ----
  # "docker attach" is a raw TTY splice: the TUI redraws and the scroll-back
  # is gone. A restart stops the session's container gracefully and resumes
  # its conversation in a new one: a fresh screen with the whole history.
  # The stop, the lock and the failures are in launch.feature (CS-LNCH-218,
  # CS-LNCH-220, CS-LNCH-221); the pane marks in tmux.feature (CS-TMUX-080).

  @new
  Scenario: CS-SESS-105 --restart[=NOUN] and the tier-1 [r] pick the session to restart
    When "claude-sandbox --restart=dunlin" or "claude-sandbox --restart" is run, or [r] is
      chosen in the tier-1 menu (CS-SESS-016)
    Then the candidates are this project's interactive sessions (CS-SESS-055: no ralph, no
      headless, no reservation) that are not paused
    And "--restart=NOUN" names one; a bare --restart uses the only candidate and names it,
      and several prompt "Which session to restart? [...]" (tier 2, CS-SESS-017/018), or
      exit 3 without a terminal; no candidate exits 2
    And a named headless, ralph, reserved or paused container is refused by name, exit 2
      (CS-LNCH-221)
    And these are refused with exit 2 before any docker call:
      | with                                                         | because                                            |
      | --attach, --join, --branch, --new, --no-session-check        | a restart picks a session and replaces its container |
      | --detach                                                     | the point is a fresh screen in this terminal       |
      | --ralph, headless                                            | not restartable                                    |
      | --worktree, --worktree=NAME, --no-worktree                   | the transcript is in the session's own place       |
      | passthrough --fork-session, --session-id, --from-pr, --teleport, -w/--worktree, a --resume without an id | a restart resumes the session's conversation by id, where it is |
    And a passthrough --continue (--continue, -c, --continue=..., or the c of a short cluster
      such as -pc, which becomes -p) given to --restart or to the tier-1 [r] is dropped, with
      one stderr line "Note: a restart resumes the session's own conversation by id, so
      --continue is not used; it was dropped." — never refused, and it reaches neither the
      new claude's argv nor its pane mark's replay; the other refusals above still stand
      beside it (then no note)
    And a --continue is dropped only where removing it changes how no other argument is
      read; it is still refused, exit 2 ("drop --continue"), when it is a flag's value, a
      whole token right after an optional-value flag that took nothing (--debug --continue
      fix-it would hand fix-it to --debug) or after a variadic's values (--allowedTools Bash
      --continue "go on", --add-dir /x -c prompt), right after an unknown flag, or in the
      uncertain tail after one; a short cluster's c can still go there (--debug -pc fix-it
      becomes --debug -p fix-it), since the token stays an option
    And a passthrough "--resume <id>" must name the session's conversation, else exit 2
      naming both ids; an id a joined session of that container holds is refused, exit 2,
      naming the container (a restart moves only a container's main conversation)
    And the tier-1 [r] drops a worktree flag the menu came with, with one note when it named
      another place than the session's
    And --restart is completed like --attach (CS-COMP-028) and named in the usage

  @new
  Scenario: CS-SESS-106 The conversation a restart resumes, and where
    Given a restart's target
    Then its records are read from resumeguard.RegistryDirs (the claude-sandbox.registry
      label's dir, else <config dir>/sessions and the legacy peers root's) at its pid class
      with resumeguard.ReadClass, the resume guard's own reader: a record still malformed
      after its retries, or failing structurally, refuses with exit 2 ("cannot tell which
      conversation ... has open"), never falling back to another record
    And the primary's record is sessions.PickPrimary's (CS-SESS-114's rule: at the class,
      at or after the creation second, not the launcher's own pid domain, the earliest) that
      started within tmuxpane.PrimaryWindow of the creation, else there is none (the
      earliest may then be a join's)
    And it is confirmed alive with resumeguard.AliveRecord (CS-SESS-089); a primary
      confirmed dead in a running container refuses, exit 2
    And its sessionId is the conversation, its cleaned name and name source come with it,
      and every other live record at the class is a joined session
    And claude must run in the session's own place: the record's cwd must be the project
      (no worktree label) or <git root>/.claude/worktrees/<worktree label>, else exit 2
      printing the cwd (registry.Printable)
    And with no primary record: a container younger than 30 s exits 1 ("not up yet");
      else a tmux pane mark of the container naming a conversation (passing ValidateRow),
      else its claude-sandbox.resume label, is the conversation, behind CS-SESS-108's
      question; neither exits 2
    And the container's claude-sandbox.configdir label must equal this launcher's raw
      CLAUDE_CONFIG_DIR, else exit 2 printing the command with the right
      CLAUDE_CONFIG_DIR; a container without the labels (an older launcher) exits 2
    And nothing the restart decides on is read from the docker ps row: it runs its own
      docker inspect of the target, by
      its 64-hex id when known, of {{json .Name}}, {{json .Config.Cmd}},
      {{json .Config.Labels}}, {{json .Created}} and {{json .State.Status}}, split on the
      raw "\x1f" (JSON escapes control characters); when the name or any of the project,
      mode, instance, registry, configdir, pidclass, worktree, resume, launchflags or model
      labels differs from the row, exactly, it refuses with exit 2: "the container's labels
      do not match its listing"
    And past that check every field it decides on — those labels, the access label, the
      creation time (RFC 3339) and the state — is the inspect's; only the 64-hex id it
      inspected by is the row's
    And nothing is stopped by any of these refusals

  @new
  Scenario: CS-SESS-107 The new container's launch
    Then it is tmuxpane.ResumeArgs of the session's mark, read as a command line:
      "--new --worktree=<w>|--no-worktree [--model m] -- --resume <id> [--name n] <replay>",
      in the target's project (the project the decision discovered it in; a mismatch
      refuses before any stop), with the same noun (CS-LNCH-218)
    And the replay comes from the old container's Config.Cmd (one docker inspect): the
      launcher's prefix (launch.CommandPrefix, shared with Build) is stripped as its labels
      predict, and tmuxpane.Record keeps the allowlisted claude flags with their values; a
      command line not in that shape replays nothing, with one note
    And the model is the launcher's --model when the launchflags label names it, else
      claude's own --model from the command line, else none (the cascade decides); this
      launch's own --model replaces it
    And a passthrough --name sets the name and makes it the user's; the user's passthrough,
      stripped of the session family (tmuxpane.StripSessionFamily), follows the replay
    And the old launch's access options (--dangerous, --ssh, --git, --docker-socket, --aws,
      --package-caches) are read ONLY from the old container's claude-sandbox.access label
      (CS-LNCH-223), which the launcher wrote at its create from its own resolution, as the
      restart's own inspect decodes it (CS-SESS-106) — never from the docker ps row
    And an option recorded from a flag or a switch ("flag", "env"), that this launch would
      not give on its own (its flags, its env, its config), is set as its flag, and one
      line names what was carried and how: "given as a flag at its launch", or
      "<CLAUDE_SANDBOX_*> was on at its launch", so a re-grant is never silent; this
      launch's own flags always win
    And an option recorded from the config ("config") that today's config no longer gives
      is never re-granted, only named: "Note: '<noun>' had <opt> from its config, which no
      longer gives it; pass it again to keep it."
    And the container's mounts, environment and command line are never read for access
      (an env file and a cascade config.yaml are session-writable); whether the command
      line's launcher prefix holds --dangerously-skip-permissions is the label's word too
    And a container without the access label (created before it) carries nothing, with one
      note: "'<noun>' predates access tracking; pass any access options again."
    And claude flags the restart does not replay are named in one note, by name only; a
      --dangerously-skip-permissions given to claude after -- is one of them, never granted
    And --resume is first after "--", so the resume guard and the resume label
      (CS-LNCH-110) read the conversation

  @new
  Scenario: CS-SESS-108 When a restart asks first
    Then the restart reads, at its decision: the turn rule over every live record of the
      container (sessionend.Turn, the session-end helper's rule), the clients
      (clients.Present: leases and the docker CLI scan), and the joined sessions
    And a running turn (a record busy, shell, unknown or malformed) refuses, exit 1:
      "busy ...; retry when its turn has ended, or attach"; nothing is stopped
    And with nothing else affected (no other client, no join, no waiting prompt, presence
      known, a primary record) there is no question: one line says the container is
      stopped and the conversation resumes here, and that anything else running there ends
    And it asks "Restart '<noun>'? [y/N]" (default No; No, Enter or a timeout exits 1 with
      nothing stopped; no terminal exits 3) when: a terminal client is attached (named:
      kind, tmux pane, since), a joined session runs there (named with its conversation,
      and that it is SIGKILLed with the container and its resume command printed and
      logged after the stop), a prompt is waiting (the prompt is dropped), presence cannot
      be told (off Linux, an unreadable /proc), or there is no primary record (the turn
      state and the open conversation are unknown; it shows the id, says a /resume or
      /clear since would stop the open one, and prints claude's picker command,
      tmuxpane.ResumePickerCommand)
    And right before the stop it reads everything again (CS-LNCH-218): a turn started
      since refuses, exit 1, with no mark touched; a new waiting prompt, a new client or
      join, or a switch of the conversation asks again with the new facts (a switch away
      from an id the user named exits 2); records that appeared on the no-record path
      naming another id ask again

  # ---- friendly session names ----
  # The instance noun is random; the name Claude Code shows in its terminal
  # title (a /rename, --name, or the name it derives) is what a person
  # recognises. The launcher cannot read a terminal's title, so it reads the
  # same name from the peer-registry record of the container's primary claude,
  # the source the tmux save hook and window label use (CS-TMUX-034).

  @new
  Scenario: CS-SESS-114 A session's name is its primary claude's registry name
    Given a listed container with a pid class and a creation time
    Then its records are read from the directory its claude-sandbox.registry
      label names, else from the launcher's <config dir>/sessions and the
      legacy peers root's sessions/ (a container from before the label)
    And a record is the container's when its pid % 256 is the class, its
      startedAt is at or after the container's creation (truncated to the
      second), and its pidDomain is not the launcher's own (a claude on the
      host sharing the directory)
    And of those the earliest is the primary's (it starts before any join;
      the rule is sessions.PickPrimary, shared with the restart, CS-SESS-106),
      and its cleaned name (internal/registry: printable, at most 200
      characters, not starting with "-") is the session's name
    And a container without a class or a creation time, a reservation, a
      missing or unreadable directory, a malformed or vanished record, or a
      record without a name gives no name — silently, never an error or a
      warning
    And each registry directory is listed once per listing, whatever the
      number of containers using it, only the records at a watched class are
      read, and no docker call is added
    And headless and ralph containers get a name when one is found

  @new
  Scenario: CS-SESS-115 The launch-time lists show the name beside the noun
    Given 2 sessions are running, "otter" named "big refactor" and "heron"
      with no name
    When a launch reports them (the tier-1 list, the list before an
      --attach/--join pick, ralph's report)
    Then the lines read "otter (big refactor)  up …" and "heron  up …", the
      labels padded to the widest
    And with one candidate the pick line reads "Using the only running
      session: otter (big refactor)"
    And the prompt "Which session to attach? [otter/heron]" and every
      "--attach=<noun>" or "--join=<noun>" the launcher prints name the noun
      only

  @new
  Scenario: CS-SESS-116 "sessions" shows the name; --json carries it
    When "claude-sandbox sessions" is run
    Then a NAME column right after INSTANCE holds the session's name, "-"
      without one, and the docker container name is in the CONTAINER column
    When "claude-sandbox sessions --json" is run
    Then each object with a name carries "sessionName"; "name" stays the
      container name, as before

  @new
  Scenario: CS-SESS-117 A shown name is printable and capped
    Given a registry record whose name holds control, bidi or zero-width
      characters, or is longer than 40 characters
    Then every listing shows it through registry.Printable, cut to 39
      characters plus "…" when longer than 40
    And the name is never part of a shell command the launcher prints

  # ---- discovery rows (field injection) ----
  # Several label values come from session-writable inputs, and docker prints
  # bind sources raw in {{.Mounts}}. Read by index from a separator-joined
  # line, a value holding the separator would shift the later fields, and one
  # holding a newline would end the row and forge the next.

  Scenario: CS-SESS-118 Every discovery field is JSON, and only the exact field count is read
    Given discovery's docker ps format
    Then every field is rendered as JSON: each label as {{json (.Label "k")}}
      (docker ps's {{.Labels}} is one comma-joined string, ambiguous when a
      value holds a comma), {{json .Names}}, .Status, .State, .CreatedAt, .ID
      and {{json .Mounts}}, and the retired slot as ""
    And JSON escapes every control character, so neither the unit separator
      nor a newline occurs inside a field: each container is exactly one line
      of exactly the format's field count, whatever its labels or bind sources
      hold
    And a line is read only when it has exactly that count and every field
      decodes as a JSON string; any other line is dropped, with one stderr
      warning naming the container when its first field decodes to a valid
      container name, else "a container"
    And no other count is accepted, earlier formats' included: docker always
      renders the whole format, which is this binary's own, so any other
      count did not come from it
    And the other lines of the listing are returned as before
    And InspectContainer's fields are JSON the same way, and the global-config
      container check lists {{json .Names}} and {{json .Mounts}}: a line it
      cannot decode fails the listing (refused unless --force), and a name
      that is not a container name is never passed to docker inspect
    And every docker inspect given names from a listing ends its flags with "--"

  Scenario: CS-SESS-119 Fields with a fixed form are validated
    Given a decoded row
    Then the row is dropped with the same warning when its name is not a
      container name, its State is not a docker container state, its ID is not
      12 to 64 lowercase hex characters, its pid class is not a decimal 0..255,
      or its resume label is not a lowercase UUID; empty values pass
    And the continue label stays as CS-LNCH-182 reads it: "1" sets it,
      anything else does not

  Scenario: CS-SESS-120 Every label discovery reads is written at create, empty when unset
    Given docker copies an image's LABEL for every key the create does not set
    Then every launch writes every label discovery reads (sessions.ReadLabels:
      project, mode, instance, version, model, confighash, inputs, pidclass,
      worktree, memorylimit, memorylimitsource, configdir, registry,
      launchflags, resume, peerroot, terminal, continue, clipboard, shadowdir),
      with an empty value when unset — instance for ralph, resume and continue
      for a launch that neither resumes nor continues
    And so an image defining claude-sandbox.resume (or any of them) cannot make
      a container read as resuming, continuing or holding a pid class
