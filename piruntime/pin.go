package piruntime

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// The pinned runtime's layout in the sandbox image, written by the pi stage
// of deploy/sandbox-image/Dockerfile. Everything under Root is owned by root
// and read-only.
const (
	// Root holds the runtime, its Node, rg, fd and the agent directory.
	Root = "/opt/narvi/pi"
	// NodePath is the Node pi runs on, apart from the image's own Node.
	NodePath = Root + "/node/bin/node"
	// CLIPath is pi's entry point, run as NodePath's first argument.
	CLIPath = Root + "/runtime/node_modules/" + PiPackage + "/dist/bundle/cli.js"
	// AgentDir is the baked template agent directory the image job checks:
	// bin/rg and bin/fd, and an auth.json symlink to TemplateAuthPath. pi
	// is never given it: each process gets its Slot's, laid out the same
	// way.
	AgentDir = Root + "/agent"
	// ToolsDir holds the pinned rg and fd, which every slot's agent
	// directory links to from bin/, where pi looks for them before PATH.
	ToolsDir = Root + "/bin"
	// ExtensionPath is Narvi's pi extension, always passed by path.
	ExtensionPath = Root + "/runtime/extension/index.ts"
)

// LockfilePath is the lockfile's repository-relative path, the one the
// review bench's target names when the bench runs on pi.
const LockfilePath = "piruntime/package-lock.json"

const (
	// PiPackage is pi's npm package.
	PiPackage = "@earendil-works/pi-coding-agent"
	// PiAIPackage is the provider package pi pins itself.
	PiAIPackage = "@earendil-works/pi-ai"
)

// Pinned is the pinned runtime, as the embedded files name it.
type Pinned struct {
	// Runtime is the runtime's name, "pi".
	Runtime string
	// PiVersion is pi's exact version.
	PiVersion string
	// PiAIVersion is the pi-ai version the lockfile resolves, the one pi
	// pins.
	PiAIVersion string
	// NodeVersion is the exact Node version pi runs on, with no "v".
	NodeVersion string
	// Digest is the SHA-256, in hex, over package.json, package-lock.json
	// and every file under extension/, in path order.
	Digest string
}

var pinned = sync.OnceValues(func() (Pinned, error) { return parse(files) })

// Pin returns the pinned runtime. It fails when the embedded files disagree
// with each other: a version, an integrity or the lockfile edited in one
// place and not in the others.
func Pin() (Pinned, error) { return pinned() }

var (
	exactVersion  = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	sha256Hex     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sha512SRI     = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)
	releaseTarget = regexp.MustCompile(`^(x86_64|aarch64)-unknown-linux-(gnu|musl)$`)
)

// architectures are the image's architectures, as dpkg names them.
var architectures = []string{"amd64", "arm64"}

// targetCPU is the CPU a release target must name for each architecture:
// a target is only ever fetched for the architecture it is pinned under,
// so an x86_64 asset pinned as arm64 would install a binary the arm64
// image cannot run, with its checksum passing.
var targetCPU = map[string]string{"amd64": "x86_64-", "arm64": "aarch64-"}

// tools are the binaries pi's search tools run, by the pin's names.
var tools = []string{"fd", "rg"}

// npmRegistry is the only place a locked package may come from.
const npmRegistry = "https://registry.npmjs.org/"

type manifest struct {
	Workspaces           []string          `json:"workspaces"`
	Engines              map[string]string `json:"engines"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Narvi                json.RawMessage   `json:"narvi"`
}

// narviBlock is package.json's "narvi" key, decoded strictly so a
// misspelled key is refused rather than read as absent.
type narviBlock struct {
	Runtime        string             `json:"runtime"`
	LockfileSha256 string             `json:"lockfileSha256"`
	Integrity      map[string]string  `json:"integrity"`
	Node           map[string]string  `json:"node"`
	Tools          map[string]toolPin `json:"tools"`
}

type toolPin struct {
	Version string     `json:"version"`
	AMD64   *toolAsset `json:"amd64"`
	ARM64   *toolAsset `json:"arm64"`
}

type toolAsset struct {
	Target string `json:"target"`
	SHA256 string `json:"sha256"`
}

func (t toolPin) asset(arch string) *toolAsset {
	if arch == "amd64" {
		return t.AMD64
	}
	return t.ARM64
}

type lockfile struct {
	LockfileVersion int                    `json:"lockfileVersion"`
	Packages        map[string]lockPackage `json:"packages"`
}

type lockPackage struct {
	Version      string            `json:"version"`
	Resolved     string            `json:"resolved"`
	Integrity    string            `json:"integrity"`
	Link         bool              `json:"link"`
	Workspaces   []string          `json:"workspaces"`
	Dependencies map[string]string `json:"dependencies"`
	// Engines is an object on the root entry; a locked package may carry
	// another shape, and only the root's is read.
	Engines json.RawMessage `json:"engines"`
}

// parse reads and cross-checks the pin's files. Every disagreement is
// reported, not only the first.
func parse(fsys fs.FS) (Pinned, error) {
	rawManifest, err := fs.ReadFile(fsys, "package.json")
	if err != nil {
		return Pinned{}, fmt.Errorf("piruntime: %w", err)
	}
	rawLock, err := fs.ReadFile(fsys, "package-lock.json")
	if err != nil {
		return Pinned{}, fmt.Errorf("piruntime: %w", err)
	}
	var m manifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		return Pinned{}, fmt.Errorf("piruntime: package.json: %w", err)
	}
	if len(m.Narvi) == 0 {
		return Pinned{}, errors.New("piruntime: package.json has no narvi block")
	}
	var n narviBlock
	dec := json.NewDecoder(bytes.NewReader(m.Narvi))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&n); err != nil {
		return Pinned{}, fmt.Errorf("piruntime: package.json narvi block: %w", err)
	}
	var lock lockfile
	if err := json.Unmarshal(rawLock, &lock); err != nil {
		return Pinned{}, fmt.Errorf("piruntime: package-lock.json: %w", err)
	}

	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}

	if n.Runtime != "pi" {
		add("narvi.runtime is %q, want %q", n.Runtime, "pi")
	}
	nodeVersion := m.Engines["node"]
	if len(m.Engines) != 1 || !exactVersion.MatchString(nodeVersion) {
		add("engines must name exactly one exact node version, got %v", m.Engines)
	}
	piVersion := m.Dependencies[PiPackage]
	if len(m.Dependencies) != 1 || !exactVersion.MatchString(piVersion) {
		add("dependencies must name exactly one exact %s version, got %v", PiPackage, m.Dependencies)
	}
	if len(m.DevDependencies) != 0 || len(m.OptionalDependencies) != 0 {
		add("package.json declares devDependencies or optionalDependencies, which the image does not install alike")
	}
	if got := slices.Sorted(maps.Keys(n.Node)); !slices.Equal(got, architectures) {
		add("narvi.node names architectures %v, want %v", got, architectures)
	}
	for arch, sum := range n.Node {
		if !sha256Hex.MatchString(sum) {
			add("narvi.node.%s is not a lowercase SHA-256: %q", arch, sum)
		}
	}
	if n.Node["amd64"] != "" && n.Node["amd64"] == n.Node["arm64"] {
		add("narvi.node.amd64 and narvi.node.arm64 are the same SHA-256: one architecture's tarball is pinned under both")
	}
	if got := slices.Sorted(maps.Keys(n.Tools)); !slices.Equal(got, tools) {
		add("narvi.tools names %v, want %v", got, tools)
	}
	for name, tool := range n.Tools {
		if !exactVersion.MatchString(tool.Version) {
			add("narvi.tools.%s.version is not exact: %q", name, tool.Version)
		}
		for _, arch := range architectures {
			a := tool.asset(arch)
			switch {
			case a == nil:
				add("narvi.tools.%s has no %s asset", name, arch)
			case !releaseTarget.MatchString(a.Target):
				add("narvi.tools.%s.%s.target is not a Linux release target: %q", name, arch, a.Target)
			case !strings.HasPrefix(a.Target, targetCPU[arch]):
				add("narvi.tools.%s.%s.target names another architecture's CPU: %q, want a %s target", name, arch, a.Target, strings.TrimSuffix(targetCPU[arch], "-"))
			case !sha256Hex.MatchString(a.SHA256):
				add("narvi.tools.%s.%s.sha256 is not a lowercase SHA-256: %q", name, arch, a.SHA256)
			}
		}
		if tool.AMD64 != nil && tool.ARM64 != nil && tool.AMD64.SHA256 == tool.ARM64.SHA256 {
			add("narvi.tools.%s.amd64 and narvi.tools.%s.arm64 are the same SHA-256: one architecture's asset is pinned under both", name, name)
		}
	}
	wantIntegrity := []string{PiAIPackage, PiPackage}
	if got := slices.Sorted(maps.Keys(n.Integrity)); !slices.Equal(got, wantIntegrity) {
		add("narvi.integrity names %v, want %v", got, wantIntegrity)
	}
	for pkg, sri := range n.Integrity {
		if !sha512SRI.MatchString(sri) {
			add("narvi.integrity[%s] is not a sha512 integrity: %q", pkg, sri)
		}
	}

	lockSum := sha256.Sum256(rawLock)
	if got := hex.EncodeToString(lockSum[:]); n.LockfileSha256 != got {
		add("narvi.lockfileSha256 is %q, but package-lock.json hashes to %q", n.LockfileSha256, got)
	}
	if lock.LockfileVersion != 3 {
		add("package-lock.json lockfileVersion is %d, want 3", lock.LockfileVersion)
	}
	root, ok := lock.Packages[""]
	if !ok {
		add("package-lock.json has no root package")
	}
	if !maps.Equal(root.Dependencies, m.Dependencies) {
		add("package-lock.json's root dependencies %v differ from package.json's %v", root.Dependencies, m.Dependencies)
	}
	var rootEngines map[string]string
	if len(root.Engines) > 0 {
		if err := json.Unmarshal(root.Engines, &rootEngines); err != nil {
			add("package-lock.json's root engines: %v", err)
		}
	}
	if !maps.Equal(rootEngines, m.Engines) {
		add("package-lock.json's root engines %v differ from package.json's %v", rootEngines, m.Engines)
	}
	if !slices.Equal(root.Workspaces, m.Workspaces) {
		add("package-lock.json's root workspaces %v differ from package.json's %v", root.Workspaces, m.Workspaces)
	}
	pi, ok := lock.Packages["node_modules/"+PiPackage]
	if !ok {
		add("package-lock.json does not lock %s", PiPackage)
	}
	if pi.Version != piVersion {
		add("package-lock.json locks %s %q, package.json names %q", PiPackage, pi.Version, piVersion)
	}
	if pi.Integrity != n.Integrity[PiPackage] {
		add("package-lock.json's %s integrity %q differs from narvi.integrity's %q", PiPackage, pi.Integrity, n.Integrity[PiPackage])
	}
	piAI, ok := lock.Packages["node_modules/"+PiAIPackage]
	if !ok {
		add("package-lock.json does not lock %s", PiAIPackage)
	}
	if want := pi.Dependencies[PiAIPackage]; !exactVersion.MatchString(want) || piAI.Version != want {
		add("package-lock.json locks %s %q, but %s pins %q", PiAIPackage, piAI.Version, PiPackage, want)
	}
	if piAI.Integrity != n.Integrity[PiAIPackage] {
		add("package-lock.json's %s integrity %q differs from narvi.integrity's %q", PiAIPackage, piAI.Integrity, n.Integrity[PiAIPackage])
	}
	for _, key := range slices.Sorted(maps.Keys(lock.Packages)) {
		p := lock.Packages[key]
		switch {
		case key == "" || slices.Contains(m.Workspaces, key):
		case p.Link:
			if !slices.Contains(m.Workspaces, p.Resolved) {
				add("package-lock.json links %s to %q, which is not a workspace", key, p.Resolved)
			}
		case !strings.HasPrefix(key, "node_modules/"):
			add("package-lock.json locks %s, which is neither a package nor a workspace", key)
		case !strings.HasPrefix(p.Resolved, npmRegistry):
			add("package-lock.json resolves %s from %q, not the npm registry", key, p.Resolved)
		case !sha512SRI.MatchString(p.Integrity):
			add("package-lock.json has no sha512 integrity for %s", key)
		}
	}

	sum, err := digest(fsys)
	if err != nil {
		problems = append(problems, err)
	}
	if len(problems) > 0 {
		return Pinned{}, fmt.Errorf("piruntime: the pin disagrees with itself: %w", errors.Join(problems...))
	}
	return Pinned{
		Runtime:     n.Runtime,
		PiVersion:   piVersion,
		PiAIVersion: piAI.Version,
		NodeVersion: nodeVersion,
		Digest:      sum,
	}, nil
}

// digest hashes package.json, package-lock.json and every file under
// extension/, in path order, each as its path, its length and its bytes,
// so no two different sets of files hash alike.
func digest(fsys fs.FS) (string, error) {
	paths := []string{"package.json", "package-lock.json"}
	err := fs.WalkDir(fsys, "extension", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("piruntime: walk extension/: %w", err)
	}
	slices.Sort(paths)
	h := sha256.New()
	for _, p := range paths {
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return "", fmt.Errorf("piruntime: %w", err)
		}
		h.Write(fmt.Appendf(nil, "%s\x00%d\x00", p, len(data)))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
