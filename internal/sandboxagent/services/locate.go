package services

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/narvidev/narvi/internal/domain/servicemanifest"
	"github.com/narvidev/narvi/internal/sandboxagent/nofollow"
)

// manifestRelPath is where a services.yml lives within a repo, relative to
// the repo's own root (§14.2: "New optional .narvi/services.yml per
// repo").
const manifestRelPath = ".narvi/services.yml"

// Read reads <workspaceDir>/<repoName>/.narvi/services.yml, unmarshals its
// YAML into a servicemanifest.RawManifest (this package owns that impure
// step -- the domain package itself never touches YAML, see
// internal/domain/servicemanifest's own doc.go), and validates the result
// via servicemanifest.Validate.
//
// found is false, with no error, when there is no manifest: the
// repository, its .narvi directory or the file does not exist -- the
// routine case of a repo that keeps to the setup.sh/start.sh contract.
// Any other failure is a real error, propagated: an entry that cannot be
// read, one that is not a regular file (a link, at the file or at a
// directory on the way, a FIFO, a directory), malformed YAML, or a
// manifest servicemanifest.Validate refuses. The file is read without
// following a link anywhere below workspaceDir (nofollow.ReadFile). found
// is false whenever err is not nil.
func Read(workspaceDir, repoName string) (manifest servicemanifest.Manifest, found bool, err error) {
	rel := filepath.Join(repoName, filepath.FromSlash(manifestRelPath))
	path := filepath.Join(workspaceDir, rel)

	data, err := nofollow.ReadFile(workspaceDir, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return servicemanifest.Manifest{}, false, nil
	}
	if err != nil {
		return servicemanifest.Manifest{}, false, fmt.Errorf("services: read %s: %w", path, err)
	}

	var raw servicemanifest.RawManifest
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return servicemanifest.Manifest{}, false, fmt.Errorf("services: parse yaml %s: %w", path, err)
	}

	manifest, err = servicemanifest.Validate(raw)
	if err != nil {
		return servicemanifest.Manifest{}, false, fmt.Errorf("services: validate %s: %w", path, err)
	}
	return manifest, true, nil
}
