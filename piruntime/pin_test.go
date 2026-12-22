package piruntime

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// TestPin_TheEmbeddedPinAgreesWithItself fails when a version, an
// integrity or the lockfile was edited in one place and not in the others.
func TestPin_TheEmbeddedPinAgreesWithItself(t *testing.T) {
	p, err := Pin()
	if err != nil {
		t.Fatalf("Pin() error = %v", err)
	}
	tests := []struct {
		name, got, want string
	}{
		{"runtime", p.Runtime, "pi"},
		{"pi version is package.json's dependency", p.PiVersion, decodeManifest(t, files).Dependencies[PiPackage]},
		{"node version is package.json's engine", p.NodeVersion, decodeManifest(t, files).Engines["node"]},
		{"digest", p.Digest, mustDigest(t, files)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want || tt.got == "" {
				t.Errorf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
	for _, v := range []string{p.PiVersion, p.PiAIVersion, p.NodeVersion} {
		if !exactVersion.MatchString(v) {
			t.Errorf("version %q is not exact", v)
		}
	}
}

// TestParse_RefusesAPinThatDisagreesWithItself edits one value at a time in
// a copy of the embedded files. A case marked rehash refreshes
// narvi.lockfileSha256 after editing the lockfile, so the check it names is
// the one that refuses it, not the hash.
func TestParse_RefusesAPinThatDisagreesWithItself(t *testing.T) {
	const otherSRI = "sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="
	piKey := "node_modules/" + PiPackage
	piAIKey := "node_modules/" + PiAIPackage
	const otherKey = "node_modules/yaml"
	tests := []struct {
		name   string
		edit   func(p pinFiles)
		rehash bool
		want   string // "" for accepted
	}{
		{"re-encoded unchanged, hash refreshed", func(pinFiles) {}, true, ""},
		{"lockfile edited without the pin", func(p pinFiles) { p.pkg(piKey)["version"] = "9.9.9" }, false, "narvi.lockfileSha256"},
		{"pi version edited in package.json only", func(p pinFiles) { p.deps()[PiPackage] = "9.9.9" }, true, "root dependencies"},
		{"pi version edited in the lockfile only", func(p pinFiles) { p.pkg(piKey)["version"] = "9.9.9" }, true, "package.json names"},
		{"pi integrity edited in the pin only", func(p pinFiles) { p.narvi("integrity")[PiPackage] = otherSRI }, false, PiPackage + " integrity"},
		{"pi integrity edited in the lockfile only", func(p pinFiles) { p.pkg(piKey)["integrity"] = otherSRI }, true, PiPackage + " integrity"},
		{"pi-ai integrity edited in the lockfile only", func(p pinFiles) { p.pkg(piAIKey)["integrity"] = otherSRI }, true, PiAIPackage + " integrity"},
		{"pi-ai is not the version pi pins", func(p pinFiles) { p.pkg(piAIKey)["version"] = "0.0.1" }, true, "pins"},
		{"node as a major only", func(p pinFiles) { p.setNode("24") }, true, "exact node"},
		{"node as a caret range", func(p pinFiles) { p.setNode("^24.0.0") }, true, "exact node"},
		{"node edited in package.json only", func(p pinFiles) { p.manifest["engines"].(map[string]any)["node"] = "24.0.0" }, true, "root engines"},
		{"pi as a range", func(p pinFiles) {
			p.deps()[PiPackage] = "^1.0.0"
			p.pkg("")["dependencies"].(map[string]any)[PiPackage] = "^1.0.0"
		}, true, "exactly one exact"},
		{"a second dependency", func(p pinFiles) {
			p.deps()["left-pad"] = "1.3.0"
			p.pkg("")["dependencies"].(map[string]any)["left-pad"] = "1.3.0"
		}, true, "exactly one exact"},
		{"lockfile root dependencies edited", func(p pinFiles) { p.pkg("")["dependencies"].(map[string]any)[PiPackage] = "9.9.9" }, true, "root dependencies"},
		{"node checksum one digit short", func(p pinFiles) { p.narvi("node")["amd64"] = strings.Repeat("a", 63) }, false, "narvi.node.amd64"},
		{"node checksum for one architecture missing", func(p pinFiles) { delete(p.narvi("node"), "arm64") }, false, "architectures"},
		{"tool checksum in upper case", func(p pinFiles) { p.tool("rg", "arm64")["sha256"] = strings.Repeat("A", 64) }, false, "narvi.tools.rg.arm64.sha256"},
		{"tool target not a Linux release", func(p pinFiles) { p.tool("fd", "amd64")["target"] = "x86_64-apple-darwin" }, false, "narvi.tools.fd.amd64.target"},
		{"arm64 tool target names the x86_64 build", func(p pinFiles) { p.tool("fd", "arm64")["target"] = "x86_64-unknown-linux-musl" }, false, "narvi.tools.fd.arm64.target names another architecture's CPU"},
		{"amd64 tool target names the aarch64 build", func(p pinFiles) { p.tool("rg", "amd64")["target"] = "aarch64-unknown-linux-gnu" }, false, "narvi.tools.rg.amd64.target names another architecture's CPU"},
		{"one tool asset's hash pinned under both architectures", func(p pinFiles) {
			p.tool("fd", "arm64")["sha256"] = p.tool("fd", "amd64")["sha256"]
		}, false, "narvi.tools.fd.amd64 and narvi.tools.fd.arm64 are the same SHA-256"},
		{"one Node tarball's hash pinned under both architectures", func(p pinFiles) {
			p.narvi("node")["arm64"] = p.narvi("node")["amd64"]
		}, false, "narvi.node.amd64 and narvi.node.arm64 are the same SHA-256"},
		{"tool version as a range", func(p pinFiles) { p.narvi("tools")["fd"].(map[string]any)["version"] = "10" }, false, "narvi.tools.fd.version"},
		{"tool asset missing", func(p pinFiles) { delete(p.narvi("tools")["fd"].(map[string]any), "arm64") }, false, "no arm64 asset"},
		{"misspelled key in the pin", func(p pinFiles) { p.manifest["narvi"].(map[string]any)["nodes"] = map[string]any{} }, false, "unknown field"},
		{"runtime renamed", func(p pinFiles) { p.manifest["narvi"].(map[string]any)["runtime"] = "opencode" }, false, "narvi.runtime"},
		{"a package resolved outside the registry", func(p pinFiles) { p.pkg(otherKey)["resolved"] = "https://example.invalid/yaml.tgz" }, true, "not the npm registry"},
		{"a package without integrity", func(p pinFiles) { delete(p.pkg(otherKey), "integrity") }, true, "no sha512 integrity"},
		{"lockfile version 2", func(p pinFiles) { p.lock["lockfileVersion"] = 2 }, true, "lockfileVersion"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := loadPinFiles(t)
			tt.edit(p)
			_, err := parse(p.fs(t, tt.rehash))
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("parse() error = %v, want nil", err)
			case tt.want != "" && err == nil:
				t.Fatalf("parse() accepted the edit, want an error naming %q", tt.want)
			case tt.want != "" && !strings.Contains(err.Error(), tt.want):
				t.Fatalf("parse() error = %v, want one naming %q", err, tt.want)
			}
		})
	}
}

// TestDigest_CoversEveryPinnedFile: the image fingerprint takes the
// digest, so a change to any file the image installs must move it.
func TestDigest_CoversEveryPinnedFile(t *testing.T) {
	base := copyFS(t)
	want := mustDigest(t, base)
	tests := []struct {
		name string
		edit func(m fstest.MapFS)
		same bool
	}{
		{"the same files", func(fstest.MapFS) {}, true},
		{"package.json", func(m fstest.MapFS) { appendByte(m, "package.json") }, false},
		{"package-lock.json", func(m fstest.MapFS) { appendByte(m, "package-lock.json") }, false},
		{"the extension's code", func(m fstest.MapFS) { appendByte(m, "extension/index.ts") }, false},
		{"the extension's manifest", func(m fstest.MapFS) { appendByte(m, "extension/package.json") }, false},
		{"a file added to the extension", func(m fstest.MapFS) { m["extension/more.ts"] = &fstest.MapFile{Data: []byte("x")} }, false},
		{"a file renamed in the extension", func(m fstest.MapFS) {
			m["extension/main.ts"] = m["extension/index.ts"]
			delete(m, "extension/index.ts")
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := copyFS(t)
			tt.edit(m)
			if got := mustDigest(t, m); (got == want) != tt.same {
				t.Errorf("digest = %s, base %s, want same = %v", got, want, tt.same)
			}
		})
	}
}

// TestExtension_DeclaresOnlyItsExtension: a skill its manifest declared
// would load under --no-skills, since the extension is passed explicitly,
// and a command it registered would run for any prompt starting with
// "/<name>".
func TestExtension_DeclaresOnlyItsExtension(t *testing.T) {
	raw, err := fs.ReadFile(files, "extension/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var ext struct {
		Type string                     `json:"type"`
		Pi   map[string]json.RawMessage `json:"pi"`
	}
	if err := json.Unmarshal(raw, &ext); err != nil {
		t.Fatal(err)
	}
	if len(ext.Pi) != 1 || string(ext.Pi["extensions"]) == "" {
		t.Errorf("extension/package.json's pi key holds %v, want only extensions", ext.Pi)
	}
	var entries []string
	if err := json.Unmarshal(ext.Pi["extensions"], &entries); err != nil || len(entries) != 1 || entries[0] != "./index.ts" {
		t.Errorf("pi.extensions = %s, want [\"./index.ts\"], the file ExtensionPath names", ext.Pi["extensions"])
	}
	if !strings.HasSuffix(ExtensionPath, "/extension/index.ts") {
		t.Errorf("ExtensionPath = %s, want the manifest's entry", ExtensionPath)
	}
	src, err := fs.ReadFile(files, "extension/index.ts")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(src, []byte("registerCommand")) {
		t.Error("extension/index.ts registers a command")
	}
}

// TestExtension_MCPLoaderBesideIt: the MCP loader a process given servers
// loads is the extension's mcp.ts, in the image as in the embedded files,
// and it hands pi's MCP extension an API whose registerCommand does
// nothing (TestRealPi_SlashPromptReachesTheModelWithServers runs it) and an
// empty store of sign-ins (TestRealPi_URLServersWithAnyHeader runs it).
func TestExtension_MCPLoaderBesideIt(t *testing.T) {
	if got, want := ImageLayout().MCPExtensionPath(), Root+"/runtime/extension/mcp.ts"; got != want {
		t.Errorf("the image's MCP loader = %s, want %s", got, want)
	}
	src, err := fs.ReadFile(files, "extension/mcp.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`import { createMcpExtension } from "@earendil-works/pi-coding-agent";`,
		"registerCommand: () => {}",
		"createMcpExtension({ credentials: NO_SIGN_INS })",
	} {
		if !bytes.Contains(src, []byte(want)) {
			t.Errorf("extension/mcp.ts does not hold %q", want)
		}
	}
}

// TestPinnedValuesAreWrittenOnlyInThePin: CI and the image build read every
// pinned value from package.json; a copy written in either drifts.
func TestPinnedValuesAreWrittenOnlyInThePin(t *testing.T) {
	p, err := Pin()
	if err != nil {
		t.Fatal(err)
	}
	n := decodeNarvi(t, files)
	forbidden := []string{
		"pi-coding-agent@", "pi-ai@",
		p.NodeVersion, "node-v" + strings.SplitN(p.NodeVersion, ".", 2)[0] + ".",
	}
	for _, tool := range n.Tools {
		forbidden = append(forbidden, tool.Version)
		for _, arch := range architectures {
			forbidden = append(forbidden, tool.asset(arch).SHA256)
		}
	}
	for _, sum := range n.Node {
		forbidden = append(forbidden, sum)
	}
	for _, sri := range n.Integrity {
		forbidden = append(forbidden, sri)
	}
	tests := []struct {
		path, reads string
	}{
		{"../.github/workflows/ci.yml", "piruntime/package.json"},
		{"../.github/workflows/pi-live.yml", "piruntime/package.json"},
		{"../deploy/sandbox-image/Dockerfile", "piruntime/package-lock.json"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			raw, err := os.ReadFile(tt.path)
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			for _, lit := range forbidden {
				if strings.Contains(text, lit) {
					t.Errorf("%s writes the pinned %q; read it from piruntime/package.json", tt.path, lit)
				}
			}
			if !strings.Contains(text, tt.reads) {
				t.Errorf("%s does not read %s", tt.path, tt.reads)
			}
		})
	}
}

// pinFiles holds decoded copies of package.json and package-lock.json.
type pinFiles struct {
	manifest, lock map[string]any
}

func loadPinFiles(t *testing.T) pinFiles {
	t.Helper()
	return pinFiles{manifest: decodeMap(t, "package.json"), lock: decodeMap(t, "package-lock.json")}
}

func decodeMap(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := fs.ReadFile(files, name)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (p pinFiles) deps() map[string]any { return p.manifest["dependencies"].(map[string]any) }

func (p pinFiles) narvi(key string) map[string]any {
	return p.manifest["narvi"].(map[string]any)[key].(map[string]any)
}

func (p pinFiles) tool(name, arch string) map[string]any {
	return p.narvi("tools")[name].(map[string]any)[arch].(map[string]any)
}

func (p pinFiles) pkg(key string) map[string]any {
	pkg, ok := p.lock["packages"].(map[string]any)[key].(map[string]any)
	if !ok {
		panic("package-lock.json locks no " + key)
	}
	return pkg
}

func (p pinFiles) setNode(v string) {
	p.manifest["engines"].(map[string]any)["node"] = v
	p.pkg("")["engines"].(map[string]any)["node"] = v
}

// fs encodes the edited files beside the embedded extension. With rehash,
// narvi.lockfileSha256 names the encoded lockfile.
func (p pinFiles) fs(t *testing.T, rehash bool) fstest.MapFS {
	t.Helper()
	m := copyFS(t)
	lock := mustMarshal(t, p.lock)
	if rehash {
		sum := sha256.Sum256(lock)
		p.manifest["narvi"].(map[string]any)["lockfileSha256"] = hex.EncodeToString(sum[:])
	}
	m["package-lock.json"] = &fstest.MapFile{Data: lock}
	m["package.json"] = &fstest.MapFile{Data: mustMarshal(t, p.manifest)}
	return m
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// copyFS copies every embedded file into a map the test may edit.
func copyFS(t *testing.T) fstest.MapFS {
	t.Helper()
	m := fstest.MapFS{}
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, p)
		m[p] = &fstest.MapFile{Data: data}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func appendByte(m fstest.MapFS, name string) {
	m[name] = &fstest.MapFile{Data: append(bytes.Clone(m[name].Data), ' ')}
}

func mustDigest(t *testing.T, fsys fs.FS) string {
	t.Helper()
	sum, err := digest(fsys)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func decodeManifest(t *testing.T, fsys fs.FS) manifest {
	t.Helper()
	raw, err := fs.ReadFile(fsys, "package.json")
	if err != nil {
		t.Fatal(err)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func decodeNarvi(t *testing.T, fsys fs.FS) narviBlock {
	t.Helper()
	var n narviBlock
	if err := json.Unmarshal(decodeManifest(t, fsys).Narvi, &n); err != nil {
		t.Fatal(err)
	}
	return n
}
