package launch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Config fingerprinting: identify the *effective* configuration a container was
// launched with, so that attaching to or joining an existing container can tell
// the user when it was built from something other than what is on disk now.
// Spec: spec/sessions.feature (CS-SESS-020..024).
//
// Two things this deliberately does NOT do:
//
//   - It does not hash the docker argv. The shadow files (CLAUDE.md,
//     .mcp.json, gitconfig) are bind-mounted from a temp
//     directory that is recreated every launch, so an argv hash would report
//     drift every single time.
//   - It does not hash the config files as found on disk. Hashing the *merged*
//     result is strictly better: a newly added upstream config.yaml changes the
//     merge and so registers as drift, while an upstream edit that a more-local
//     file fully overrides does not — which is correct, because the effective
//     launch really is identical (CS-SESS-024).

// Kind classifies a fingerprint input for the human-readable drift report.
type Kind string

const (
	KindConfig Kind = "config"
	KindEnv    Kind = "env"
	KindImage  Kind = "image"
	KindShadow Kind = "shadow"
)

// InputDigest is one contributing file and a digest of what it contributed.
type InputDigest struct {
	Path   string `json:"p"`
	Digest string `json:"d"`
	Kind   Kind   `json:"k"`
}

type hostAccess struct {
	SSH, Git, DockerSocket, AWS, PackageCaches bool
}

func shortDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:8]
}

// fingerprintTextHook, when set (tests only, export_test.go), receives the
// non-file text configFingerprint hashes, so a test can assert what a launch
// does NOT add to it (CS-LNCH-189: no network line when none applied).
var fingerprintTextHook func(string)

// configFingerprint hashes the effective launch and returns the hash plus the
// per-file digests used to explain a mismatch.
func (in *Inputs) configFingerprint(p *Plan, ha hostAccess, sharedPeerRegistry, globalLinked bool, awsTokenCache string) (string, []InputDigest) {
	inputs := make([]InputDigest, 0, len(in.Env)+len(in.shadowDigests)+2)

	// (1) The merged cascade config. Canonical JSON of the post-merge struct:
	// this is the value that actually governs the launch, whatever combination
	// of files across the tree produced it.
	merged, _ := json.Marshal(in.Cfg)
	inputs = append(inputs, InputDigest{Path: "<merged config>", Digest: shortDigest(merged), Kind: KindConfig})

	// (2) Env files, in cascade order, by content — docker reads --env-file at
	// create time, so the contents are what matter, not just the paths. The
	// snapshot's bytes are the ones docker gets (CS-LNCH-132), so the hash
	// describes the container, not a later re-read; the Path stays the
	// original for the drift explanation.
	for _, ef := range in.Env {
		inputs = append(inputs, InputDigest{Path: ef.Path, Digest: shortDigest(ef.Content), Kind: KindEnv})
	}

	// (3)+(4) The image: which Dockerfile and context produced it, and the ID
	// of the image actually used, so an out-of-band rebuild counts as drift.
	inputs = append(inputs, InputDigest{
		Path:   in.ImageName,
		Digest: shortDigest([]byte(in.ImageID)),
		Kind:   KindImage,
	})

	// (5) The generated shadow files, by content (collected in tempFile).
	inputs = append(inputs, in.shadowDigests...)

	// CS-LNCH-189: the APPLIED launcher network, as a pseudo input so the
	// drift report names it. Only when applied: key-off and stood-down
	// launches hash exactly as before this feature (the globalConfig=linked
	// precedent below).
	if in.Network != "" {
		inputs = append(inputs, InputDigest{Path: NetworkInput, Digest: shortDigest([]byte(in.Network)), Kind: KindNetwork})
	}

	// (6)(7)(8) Everything else that shapes the container but is not a file.
	// Mounts are normalized to the container path plus its ro/rw flag: host
	// paths of shadow mounts are per-launch temp paths and are already covered
	// by their content digests above.
	var env strings.Builder
	for _, v := range normalizedMounts(p.Volumes) {
		fmt.Fprintf(&env, "mount=%s\n", v)
	}
	fmt.Fprintf(&env, "ssh=%t git=%t docker=%t aws=%t packageCaches=%t\n", ha.SSH, ha.Git, ha.DockerSocket, ha.AWS, ha.PackageCaches)
	// CS-LNCH-237: where AWS sign-ins live, as APPLIED (a stood-down launch
	// hashes "readonly"). Only with aws on, so no other launch moves. The
	// mount lines above cannot tell "sandbox" from "host" (container path and
	// flag only), and the tmpfs of "container" is not a -v at all.
	if ha.AWS {
		fmt.Fprintf(&env, "awsTokenCache=%s\n", awsTokenCache)
	}
	// CS-LNCH-052: hashed, unlike the per-session choices excluded below. It
	// is a property of the environment — identical for every session of one
	// config — and attach/join skip mount assembly, so a container launched
	// without the bridge cannot message across trees however the config reads
	// now. The resolved mounts above already move with it; this line makes the
	// dependency explicit rather than incidental. It is the APPLIED value: a
	// session whose bridge stood down (CS-LNCH-054/055/107) launched exactly as
	// with the key off and hashes like one.
	fmt.Fprintf(&env, "sharedPeerRegistry=%t\n", sharedPeerRegistry)
	// CS-GCFG-030: the global config layout. Only a LINKED launch adds the
	// line, so legacy, missing, refused and CLAUDE_CONFIG_DIR launches hash
	// exactly as before this feature. The mount set above moves with it (a
	// linked launch has no .claude.json mount); the line makes the dependency
	// explicit. A container launched before a migrate holds the old inode, and
	// one launched linked has no file after a revert: attach reports drift in
	// both directions (CS-GCFG-031).
	if globalLinked {
		env.WriteString("globalConfig=linked\n")
	}
	// CS-LNCH-189: a property of the container attach and join cannot change.
	if in.Network != "" {
		fmt.Fprintf(&env, "network=%s\n", in.Network)
	}
	// CS-LNCH-201: the WANTED host clipboard bridge (the requested value,
	// on by default for an interactive kind; never for headless or ralph).
	// Wanted, not applied: a structural stand-down is recorded by the
	// clipboard label, and hashing the request keeps drift a configuration
	// question a nested drift check answers as the host does. The bridge
	// mount and the display target are never hashed (a per-launch shadow
	// path; a property of the operator's shell). Off adds nothing.
	if in.ClipboardWanted {
		env.WriteString("hostClipboard=on\n")
	}
	// CS-LNCH-254: the WANTED ssh-agent forward, by the clipboard rule:
	// whether it applies depends on the launcher's SSH_AUTH_SOCK, which is
	// not hashed (CS-LNCH-181). Never the socket path. Off and ralph add
	// nothing.
	if in.SSHAgent.Want && !in.RalphMode {
		env.WriteString("sshAgent=forward\n")
	}
	fmt.Fprintf(&env, "uid=%d gid=%d user=%s home=%s\n", in.HostUID, in.HostGID, in.HostUser, in.Home)
	fmt.Fprintf(&env, "memory=%s\n", p.MemoryLimit)
	// CS-LNCH-112: the APPLIED value (cascade.Config.OOMScoreAdj is json:"-"),
	// a property of the container that attach and join cannot change.
	fmt.Fprintf(&env, "oomScoreAdj=%d\n", p.OOMScoreAdj)

	// Excluded on purpose: model, passthrough args, --limit, the instance noun,
	// the pid class (CS-LNCH-040), the worktree name and the config key behind
	// it (CS-LNCH-044, json:"-"), --detach (Inputs.Detached, CS-LNCH-118:
	// how the first client connects, not what the container is) and the
	// container name. Those are per-session
	// choices, not the environment, and would make every new session look like
	// drift. The model and the worktree are reported separately, since
	// attaching cannot change them (CS-SESS-027, CS-SESS-047).
	if fingerprintTextHook != nil {
		fingerprintTextHook(env.String())
	}
	h := sha256.New()
	for _, d := range inputs {
		fmt.Fprintf(h, "%s\x00%s\x00%s\n", d.Kind, d.Path, d.Digest)
	}
	h.Write([]byte(env.String()))
	return hex.EncodeToString(h.Sum(nil))[:12], inputs
}

// normalizedMounts reduces -v specs to "containerPath:mode", sorted, dropping
// the host side so per-launch temp paths do not leak into the hash.
func normalizedMounts(volumes []string) []string {
	out := make([]string, 0, len(volumes))
	for _, v := range volumes {
		parts := strings.Split(v, ":")
		switch len(parts) {
		case 2:
			out = append(out, parts[1]+":rw")
		case 3:
			out = append(out, parts[1]+":"+parts[2])
		default:
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func encodeInputs(inputs []InputDigest) string {
	b, err := json.Marshal(inputs)
	if err != nil {
		return "[]"
	}
	// CS-LNCH-226: encoding/json escapes control characters but not bidi
	// controls, which a path may hold; escaped, the label holds neither.
	return escapeBidi(string(b))
}

// DecodeInputs parses a claude-sandbox.inputs label. A malformed or absent
// label yields no inputs, which the drift report renders as "unknown" rather
// than as a spurious list of changes.
func DecodeInputs(s string) []InputDigest {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []InputDigest
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil
	}
	return out
}

// DriftChange is one difference between a container's recorded inputs and the
// inputs of the launch we would perform now.
type DriftChange struct {
	Path string
	How  string // "changed", "added", "removed"
	Kind Kind
}

// Drift compares the inputs recorded on a container against current inputs.
// Returns nil when they agree.
func Drift(was, now []InputDigest) []DriftChange {
	oldByPath := map[string]InputDigest{}
	for _, d := range was {
		oldByPath[d.Path] = d
	}
	newByPath := map[string]InputDigest{}
	for _, d := range now {
		newByPath[d.Path] = d
	}
	var out []DriftChange
	for _, d := range now {
		prev, ok := oldByPath[d.Path]
		switch {
		case !ok:
			out = append(out, DriftChange{Path: d.Path, How: "added", Kind: d.Kind})
		case prev.Digest != d.Digest:
			out = append(out, DriftChange{Path: d.Path, How: "changed", Kind: d.Kind})
		}
	}
	for _, d := range was {
		if _, ok := newByPath[d.Path]; !ok {
			out = append(out, DriftChange{Path: d.Path, How: "removed", Kind: d.Kind})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].How != out[j].How {
			return out[i].How < out[j].How
		}
		return out[i].Path < out[j].Path
	})
	return out
}
