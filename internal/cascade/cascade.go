// Package cascade merges the .claude-sandbox/config.yaml cascade and resolves
// cascade-wide values. Merge semantics (spec/config-cascade.feature, CS-CASC):
// files are merged root-first; scalars and maps from more-local files win
// key-by-key; arrays append; `mounts` entries with the same host+container are
// overridden by the most local definition instead of duplicated.
package cascade

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/kmacmcfarlane/claude-sandbox/internal/paths"
)

// PrintReport prints the cascade report (root → project; later overrides
// earlier) listing each contributing .claude-sandbox/ level and its files.
// Prints nothing when no level contributes. Used by both launch and init
// (CS-LNCH-024, CS-INIT-019).
func PrintReport(w io.Writer, project string) {
	PrintReportChain(w, paths.Chain(project, ""))
}

// PrintReportChain is PrintReport over an explicit search chain (most-local
// first, paths.Chain) — a linked worktree's includes its main checkout
// (CS-CASC-032).
func PrintReportChain(w io.Writer, chain []string) {
	printReport(w, chain, func(p string) bool { return fileExists(p) })
}

// PrintReportSnapshot is PrintReportChain whose config.yaml entries come from
// the launch's snapshot rather than a fresh look at the disk (CS-CASC-046):
// the report names exactly the config files the launch merged.
func PrintReportSnapshot(w io.Writer, chain []string, configs []ConfigFile) {
	have := make(map[string]bool, len(configs))
	for _, c := range configs {
		have[c.Path] = true
	}
	printReport(w, chain, func(p string) bool { return have[p] })
}

func printReport(w io.Writer, chain []string, hasConfig func(string) bool) {
	type line struct {
		dir   string
		files []string
	}
	var lines []line
	for _, lvl := range paths.SandboxLevelsChain(chain) {
		sb := paths.SandboxDir(lvl)
		var has []string
		if hasConfig(filepath.Join(sb, "config.yaml")) {
			has = append(has, "config.yaml")
		}
		if fileExists(filepath.Join(sb, "env")) {
			has = append(has, "env")
		}
		if fileExists(filepath.Join(sb, "Dockerfile")) {
			has = append(has, "Dockerfile (nearest wins)")
		}
		if len(has) > 0 {
			lines = append(lines, line{dir: sb, files: has})
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintln(w, "Sandbox config cascade (root → project; later overrides earlier):")
	for _, l := range lines {
		fmt.Fprintf(w, "  %s/  →  ", l.dir)
		for i, f := range l.files {
			if i > 0 {
				fmt.Fprint(w, " ")
			}
			fmt.Fprint(w, f)
		}
		fmt.Fprintln(w)
	}
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// Mount is one extra volume mount. Container is optional in a config file:
// absent, null or "" means the same path as Host (CS-CASC-048). The default
// is applied by LoadSnapshot before the dedupe, so dedupe, Validate, mount
// assembly, the same-path cover checks and the drift fingerprint all see the
// filled-in value: an omitted container and an explicit same-path one are
// one entry with one argv.
type Mount struct {
	Host      string `yaml:"host"`
	Container string `yaml:"container"`
	Writable  bool   `yaml:"writable"`
}

// HostAccessEntry toggles one host resource.
type HostAccessEntry struct {
	Enabled *bool `yaml:"enabled"`
}

// AWSAccess is the aws host-access entry: Enabled as for every entry, plus
// where AWS sign-ins live (CS-LNCH-229..240).
type AWSAccess struct {
	Enabled *bool `yaml:"enabled"`
	// TokenCache is "sandbox" (the default), "host" or "readonly"
	// (CS-LNCH-231). json:"-": the APPLIED mode is hashed on its own line
	// (CS-LNCH-237), so an unset key and an explicit default hash alike, and
	// the merged config's JSON form stays what it was before the key existed.
	TokenCache *string `yaml:"tokenCache" json:"-"`
}

// SSHAccess is the ssh host-access entry: Enabled as for every entry, plus
// whether the shell's ssh-agent is forwarded (CS-LNCH-247..255).
type SSHAccess struct {
	Enabled *bool `yaml:"enabled"`
	// Agent is "forward" or "off" (CS-LNCH-247); unset follows Enabled for a
	// terminal launch. json:"-": the WANTED forward is hashed on its own line
	// (CS-LNCH-254), so the merged config's JSON form stays what it was
	// before the key existed.
	Agent *string `yaml:"agent" json:"-"`
}

// HostAccess groups the mountable host resources.
type HostAccess struct {
	SSH          SSHAccess       `yaml:"ssh"`
	Git          HostAccessEntry `yaml:"git"`
	DockerSocket HostAccessEntry `yaml:"dockerSocket"`
	AWS          AWSAccess       `yaml:"aws"`
	// PackageCaches keeps go/npm/pip downloads on the host under
	// ~/.cache/claude-sandbox (CS-LNCH-035..037).
	PackageCaches HostAccessEntry `yaml:"packageCaches"`
}

// Config is the effective merged configuration.
type Config struct {
	Model              string `yaml:"model"`
	MemoryLimit        string `yaml:"memoryLimit"`
	DisableUpdateCheck bool   `yaml:"disableUpdateCheck"`
	// Dangerous passes --dangerously-skip-permissions to claude/ralph, like
	// the --dangerous flag or CLAUDE_SANDBOX_DANGEROUS=1 (CS-LNCH-038).
	Dangerous bool `yaml:"dangerous"`
	// Worktree turns claude's --worktree mode on or off for every launch
	// (CS-LNCH-041/042). A pointer, because the default differs by launch
	// kind (off interactive, on ralph) and an explicit value must be
	// distinguishable from unset. Excluded from the JSON form
	// the config-drift fingerprint hashes: it is a per-session choice, like
	// the model (CS-LNCH-044).
	Worktree *bool `yaml:"worktree" json:"-"`
	// SharedPeerRegistry bridges Claude Code's peer registry and messaging
	// sockets across containers whose CLAUDE_CONFIG_DIR differs
	// (CS-LNCH-049..055). Opt-in, default off: the config-dir split is
	// usually a deliberate work/personal boundary. A pointer, because
	// resolution is tri-state (CS-LNCH-052) — a falsy
	// CLAUDE_SANDBOX_SHARED_PEER_REGISTRY must be able to turn an upstream
	// "true" off for one session, which an OR shape cannot express.
	// json:"-" like Worktree, but for the opposite reason: the APPLIED
	// value (CS-LNCH-054/055) is hashed explicitly by the drift fingerprint, so hashing the
	// key here as well would only make an unset key and an explicit
	// "false" — which launch identically — look like drift against each other.
	SharedPeerRegistry *bool `yaml:"sharedPeerRegistry" json:"-"`
	// SandboxNetwork puts new containers on the launcher's user-defined
	// Docker network, whose DNS forwards to the host's resolver
	// (CS-LNCH-185..191, CS-LNCH-193). Default ON (CS-LNCH-188, operator
	// answer 102 a); false turns it off.
	// Tri-state and json:"-" for SharedPeerRegistry's reasons: a falsy
	// CLAUDE_SANDBOX_NETWORK must turn an upstream "true" off, and the
	// APPLIED network is hashed explicitly (CS-LNCH-189).
	SandboxNetwork *bool `yaml:"sandboxNetwork" json:"-"`
	// HostClipboard turns on the write-only host clipboard bridge
	// (CS-LNCH-194..203). Default ON (operator answer 135); false turns it
	// off. Tri-state and json:"-" for
	// SharedPeerRegistry's reasons: a falsy CLAUDE_SANDBOX_HOST_CLIPBOARD
	// must turn an upstream "true" off, and the WANTED value is hashed
	// explicitly (CS-LNCH-201).
	HostClipboard *bool `yaml:"hostClipboard" json:"-"`
	// EndOnHangup ends a session after its turn when its terminal hangs up
	// (CS-LNCH-206..210). Default ON (host parity: claude on the host ends
	// with its terminal); false keeps the container running, reattachable.
	// Tri-state for SharedPeerRegistry's reason; json:"-" because it is a
	// per-session choice, recorded in a label and never hashed.
	EndOnHangup   *bool      `yaml:"endOnHangup" json:"-"`
	TrackInHost   *bool      `yaml:"trackInHost"`
	BaseOnly      bool       `yaml:"baseOnly"`
	DockerfileDir string     `yaml:"dockerfileDir"`
	Dockerfile    string     `yaml:"dockerfile"`
	HostAccess    HostAccess `yaml:"hostAccess"`
	Mounts        []Mount    `yaml:"mounts"`

	// DetachKeys overrides the key sequence that detaches from an attached
	// session. Empty means the built-in default; see defaultDetachKeys.
	DetachKeys string `yaml:"detachKeys"`

	// OOMScoreAdj is the container's oom_score_adj (CS-LNCH-112), which makes
	// sandbox processes the kernel's preferred victims when the HOST runs out
	// of memory. A pointer, because an explicit 0 (docker's default) must be
	// distinguishable from unset (the launcher's default). json:"-" because
	// the APPLIED value is hashed explicitly by the drift fingerprint, so an
	// unset key and an explicit default hash alike.
	OOMScoreAdj *int `yaml:"oomScoreAdj" json:"-"`

	// Timezone is the container's TZ (CS-LNCH-213..217, CS-CASC-050): nil or
	// "host" passes the host's zone, the off set (none/off/false/0/no) passes
	// nothing, any other value is an explicit TZ. Text, so yaml's false/no
	// arrive as words (the merge's map round trip). json:"-": the value is
	// derived from the launcher's environment and never hashed (CS-LNCH-217).
	Timezone *string `yaml:"timezone" json:"-"`
}

// ConfigFile is one config.yaml as read at launch (CS-CASC-046): the launch
// hands every consumer these bytes — the merge, the trackInHost resolution,
// the key sources and the cascade report — never the path to re-read. The
// file under Path is session-writable (the project tree is mounted rw), so a
// second read could see other bytes than the first; env files follow the
// same rule (EnvFile, CS-LNCH-132).
type ConfigFile struct {
	Path    string // the original path, for messages and sources
	Content []byte
}

// ReadConfigFiles snapshots every path, in order, one read each, through
// ReadRegularFile (CS-CASC-047): a FIFO, device or socket planted at a
// config.yaml fails at once instead of hanging the launch. Any unreadable or
// non-regular file is an error naming it: a launch must never proceed past a
// config file it could not read.
func ReadConfigFiles(files []string) ([]ConfigFile, error) {
	out := make([]ConfigFile, 0, len(files))
	for _, f := range files {
		raw, err := ReadRegularFile(f)
		if err != nil {
			// The *fs.PathError already names f; keep its cause only, so the
			// path prints once (errors.Is still sees the cause).
			var pe *fs.PathError
			if errors.As(err, &pe) && pe.Path == f {
				err = pe.Err
			}
			return nil, fmt.Errorf("cascade: reading %s: %w", f, err)
		}
		out = append(out, ConfigFile{Path: f, Content: raw})
	}
	return out, nil
}

// ConfigPaths returns the snapshot's paths, in order.
func ConfigPaths(snap []ConfigFile) []string {
	out := make([]string, len(snap))
	for i, c := range snap {
		out[i] = c.Path
	}
	return out
}

// Load parses and deep-merges the config files (root-first order, as returned
// by paths.CollectUp). A nil/empty file list yields a zero Config. It is
// ReadConfigFiles followed by LoadSnapshot; the launch path calls the two
// itself so the rest of the launch shares the snapshot (CS-CASC-046).
func Load(files []string) (*Config, error) {
	snap, err := ReadConfigFiles(files)
	if err != nil {
		return nil, err
	}
	return LoadSnapshot(snap)
}

// LoadSnapshot parses and deep-merges already-read config files (root-first).
func LoadSnapshot(snap []ConfigFile) (*Config, error) {
	merged := map[string]any{}
	for _, f := range snap {
		var doc map[string]any
		if err := yaml.Unmarshal(f.Content, &doc); err != nil {
			return nil, fmt.Errorf("cascade: parsing %s: %w", f.Path, err)
		}
		if doc == nil {
			continue // fully-commented sparse file
		}
		merged = mergeMaps(merged, doc)
	}
	if mounts, ok := merged["mounts"].([]any); ok {
		merged["mounts"] = dedupeMounts(defaultMountContainers(mounts))
	}
	out, err := yaml.Marshal(merged)
	if err != nil {
		return nil, err
	}
	cfg := &Config{}
	if err := yaml.Unmarshal(out, cfg); err != nil {
		return nil, fmt.Errorf("cascade: invalid merged config (%v): %w", ConfigPaths(snap), err)
	}
	return cfg, nil
}

// mergeMaps merges src over dst: maps recurse, slices append, scalars replace.
func mergeMaps(dst, src map[string]any) map[string]any {
	for k, sv := range src {
		dv, exists := dst[k]
		if !exists {
			dst[k] = sv
			continue
		}
		switch svt := sv.(type) {
		case map[string]any:
			if dvt, ok := dv.(map[string]any); ok {
				dst[k] = mergeMaps(dvt, svt)
				continue
			}
		case []any:
			if dvt, ok := dv.([]any); ok {
				dst[k] = append(dvt, svt...)
				continue
			}
		}
		dst[k] = sv
	}
	return dst
}

// defaultMountContainers fills in an absent, null or empty "container" with
// the entry's "host" (CS-CASC-048). The launcher applies no normalization to
// host (no ~ expansion, no cleaning: it reaches -v verbatim), so the default
// is that string as written. An entry without a string host is left alone
// for Validate to name.
func defaultMountContainers(mounts []any) []any {
	for i, m := range mounts {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		h, ok := mm["host"].(string)
		if !ok || h == "" {
			continue
		}
		c := mm["container"]
		if cs, isStr := c.(string); c == nil || (isStr && cs == "") {
			cp := make(map[string]any, len(mm)+1)
			for k, v := range mm {
				cp[k] = v
			}
			cp["container"] = h
			mounts[i] = cp
		}
	}
	return mounts
}

// dedupeMounts keeps, for each host+container pair, only the LAST (most
// local) entry, at its last position — matching the yq
// `reverse | unique_by(host+"|"+container) | reverse` pipeline.
func dedupeMounts(mounts []any) []any {
	type key struct{ host, container string }
	keyOf := func(m any) key {
		mm, _ := m.(map[string]any)
		h, _ := mm["host"].(string)
		c, _ := mm["container"].(string)
		return key{h, c}
	}
	seen := map[key]bool{}
	var revKept []any
	for i := len(mounts) - 1; i >= 0; i-- {
		k := keyOf(mounts[i])
		if seen[k] {
			continue
		}
		seen[k] = true
		revKept = append(revKept, mounts[i])
	}
	out := make([]any, 0, len(revKept))
	for i := len(revKept) - 1; i >= 0; i-- {
		out = append(out, revKept[i])
	}
	return out
}

// Validate checks structural requirements of the merged config.
func (c *Config) Validate(files []string) error {
	for i, m := range c.Mounts {
		if m.Host == "" {
			return fmt.Errorf("mounts[%d] in the merged sandbox config requires 'host' (cascade: %v)", i, files)
		}
		// Docker refuses a bind target that is not absolute; say so before
		// any image work. With container omitted it is host itself
		// (CS-CASC-048), so a relative or ~ host lands here.
		if !filepath.IsAbs(m.Container) {
			return fmt.Errorf("mounts[%d] in the merged sandbox config: container path '%s' is not absolute (an omitted 'container' is the same path as 'host') (cascade: %v)", i, m.Container, files)
		}
	}
	return nil
}

// readable reads the files that can be read, skipping the rest: the
// path-taking helpers below have always ignored an unreadable file. It reads
// through ReadRegularFile, so a FIFO is skipped rather than waited on.
func readable(files []string) []ConfigFile {
	out := make([]ConfigFile, 0, len(files))
	for _, f := range files {
		if raw, err := ReadRegularFile(f); err == nil {
			out = append(out, ConfigFile{Path: f, Content: raw})
		}
	}
	return out
}

// TrackInHostResolveOf resolves trackInHost over a snapshot exactly as the
// launch does (CS-INIT-034): the snapshot goes through LoadSnapshot, the
// launch's own merge, and the result is cfg.TrackInHost. So yaml.v3 decides
// the spelling (True, yes, on, y are true — YAML 1.1 bools decoded into a
// typed bool), a null override (`trackInHost: ~` or no value) unsets an
// upstream value, and a nested key of the same name is not trackInHost.
// isSet is false when the merged value is unset (the caller's default is
// false). source is the most-local file whose top-level trackInHost the merge
// kept ("" when unset). A snapshot the launch could not merge is an error
// naming the file (CS-INIT-035), as it would fail the next launch.
func TrackInHostResolveOf(snap []ConfigFile) (value, isSet bool, source string, err error) {
	cfg, err := LoadSnapshot(snap)
	if err != nil {
		// A merge that fails on trackInHost's own value (a string, a
		// number) names the whole cascade; name the file that set it.
		if src := KeySourceOf(snap, "trackInHost"); src != "" {
			for _, f := range snap {
				if f.Path != src {
					continue
				}
				var one struct {
					TrackInHost *bool `yaml:"trackInHost"`
				}
				if kerr := yaml.Unmarshal(f.Content, &one); kerr != nil {
					return false, false, "", fmt.Errorf("cascade: invalid trackInHost in %s: %w", src, kerr)
				}
			}
		}
		return false, false, "", err
	}
	if cfg.TrackInHost == nil {
		return false, false, "", nil
	}
	return *cfg.TrackInHost, true, KeySourceOf(snap, "trackInHost"), nil
}

// TrackInHost resolves the cascade-wide trackInHost from the files
// (root-first) with the launch's merge; default false. It is lenient, as the
// path-taking helpers have always been: an unreadable file is skipped and a
// cascade that does not parse reads as unset. Callers that must agree with a
// launch (init) use TrackInHostResolveOf over a snapshot and its error.
func TrackInHost(files []string) bool {
	v, _, _, _ := TrackInHostResolveOf(readable(files))
	return v
}

// TrackInHostExplicit reports whether the cascade sets trackInHost, and the
// resolved value when so (lenient, as TrackInHost).
func TrackInHostExplicit(files []string) (value, isSet bool) {
	value, isSet, _, _ = TrackInHostResolveOf(readable(files))
	return value, isSet
}

// TrackInHostSource returns the most-local file whose trackInHost the merge
// kept ("" when unset; lenient, as TrackInHost). files are root-first.
func TrackInHostSource(files []string) string {
	_, _, src, _ := TrackInHostResolveOf(readable(files))
	return src
}

// MemoryLimitSource returns the most-local config file that sets memoryLimit
// ("" when none does), for the OOM report and the container's labels
// (CS-CASC-036). files are root-first, as Load takes them. A file that sets
// the key to an empty value still counts — it is what the merge took — and
// the caller then reports the default.
func MemoryLimitSource(files []string) string {
	return KeySource(files, "memoryLimit")
}

// MemoryLimitSourceOf is MemoryLimitSource over a snapshot (CS-CASC-046).
func MemoryLimitSourceOf(snap []ConfigFile) string {
	return KeySourceOf(snap, "memoryLimit")
}

// KeySource returns the most-local config file that sets the top-level key
// ("" when none does). The cascade keeps no per-key provenance, so the few
// callers that must name a key's file (memoryLimit's OOM report, CS-CASC-036;
// an invalid oomScoreAdj, CS-LNCH-112) look the key up per file.
func KeySource(files []string, key string) string {
	return KeySourceOf(readable(files), key)
}

// KeySourceOf is KeySource over a snapshot (CS-CASC-046): the launch names a
// key's file from the same bytes it merged.
func KeySourceOf(snap []ConfigFile, key string) string {
	return KeyPathSourceOf(snap, key)
}

// KeyPathSourceOf is KeySourceOf for a nested key, e.g. ("hostAccess", "aws",
// "tokenCache"): the most-local file whose YAML holds the whole path, ""
// when none does.
func KeyPathSourceOf(snap []ConfigFile, path ...string) string {
	src := ""
	for _, f := range snap {
		var doc map[string]any
		if yaml.Unmarshal(f.Content, &doc) != nil {
			continue
		}
		var cur any = doc
		found := len(path) > 0
		for _, k := range path {
			m, ok := cur.(map[string]any)
			if !ok {
				found = false
				break
			}
			if cur, ok = m[k]; !ok {
				found = false
				break
			}
		}
		if found {
			src = f.Path
		}
	}
	return src
}
