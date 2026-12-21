package piproc

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"github.com/narvidev/narvi/piruntime"
)

// Slots hands out the run directories of the pi processes one sandbox agent
// runs at once (a primary and its sub-agents), each a piruntime.Slot under
// one directory (piruntime.ProcDir in the image). A slot is handed to one
// process at a time and handed out again only once that process's exit is
// confirmed (Process.Stop), so no spawn resets a directory a running
// process still uses.
type Slots struct {
	procDir string

	mu   sync.Mutex
	busy map[int]bool
}

// NewSlots returns the slots under procDir, all free.
func NewSlots(procDir string) *Slots {
	return &Slots{procDir: procDir, busy: map[int]bool{}}
}

// acquire hands out the lowest free slot.
func (s *Slots) acquire() (piruntime.Slot, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for s.busy[n] {
		n++
	}
	s.busy[n] = true
	return piruntime.SlotIn(s.procDir, n), n
}

// release frees slot n.
func (s *Slots) release(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.busy, n)
}

// The modes of a slot's root-owned directories.
const (
	// slotDirMode is the slot itself: root's, others may pass through.
	slotDirMode fs.FileMode = 0o755
	// agentDirMode is the agent directory and its bin/: anyone may read
	// and enter them, nobody may write them.
	agentDirMode fs.FileMode = 0o555
	// modelsFileMode is the models file: anyone may read it, nobody may
	// write it.
	modelsFileMode fs.FileMode = 0o444
	// mcpFileMode is the MCP configuration: it may hold a sandbox secret's
	// value, so only root and the runtime's group may read it, as the
	// command environment file, and nobody may write it.
	mcpFileMode fs.FileMode = 0o440
)

// The entries of a slot's agent directory, and of its bin/. The agent
// directory also holds the configuration files of the spawn
// (agentDirEntriesFor).
var (
	agentDirEntries = []string{authFileName, "bin"}
	agentBinEntries = []string{"fd", "rg"}
)

// agentFile is a configuration file a slot's agent directory holds for one
// spawn: piruntime.ModelsFileName when it declares models,
// piruntime.MCPFileName when it has MCP servers.
type agentFile struct {
	name string
	data []byte
	mode fs.FileMode
}

// agentFilesFor is the files a spawn's agent directory holds, by name: the
// models file when modelsFile is not nil, the MCP configuration when
// mcpFile is not nil.
func agentFilesFor(modelsFile, mcpFile []byte) []agentFile {
	var files []agentFile
	if mcpFile != nil {
		files = append(files, agentFile{name: piruntime.MCPFileName, data: mcpFile, mode: mcpFileMode})
	}
	if modelsFile != nil {
		files = append(files, agentFile{name: piruntime.ModelsFileName, data: modelsFile, mode: modelsFileMode})
	}
	return files
}

// agentDirEntriesFor is what the agent directory holds, sorted: files
// beside auth.json and bin/.
func agentDirEntriesFor(files []agentFile) []string {
	entries := slices.Clone(agentDirEntries)
	for _, f := range files {
		entries = append(entries, f.name)
	}
	slices.Sort(entries)
	return entries
}

// afterSlotPrepared runs once PrepareSlot has laid out and checked a slot,
// before anything starts in it. A test replaces it to point the providers
// of the models.json at its fake, or to plant what a command could have
// left there; it does nothing otherwise.
var afterSlotPrepared = func(piruntime.Slot) {}

// PrepareSlot lays slot out afresh for a spawn (piruntime.Slot's doc): the
// slot directory recreated root's, its agent directory holding exactly
// bin/rg and bin/fd, symlinks to toolsDir's, auth.json, a symlink to the
// slot's auth file, reset in a directory the runtime's user owns to
// piruntime.AuthFile's bytes for chatgpt ({} when nil), when models is not
// empty, models.json, piruntime.ModelsFile's bytes for them, root's and
// read-only (technical plan §45.3), and, when mcpFile is not nil, mcp.json
// holding it, root's, readable by the runtime's group alone and read-only
// (piruntime.BuildMCP); pi's own HOME empty, root's and read-only; its
// TMPDIR empty and the runtime user's. Nothing a previous process in the
// slot, or a command it ran, left there survives. The slot's parent is
// created root's if missing, and must then be a directory only root can
// write, whose own parent is too. A set of models ModelsFile refuses, or a
// token AuthFile refuses, refuses the slot before anything is laid out.
func PrepareSlot(slot piruntime.Slot, toolsDir string, own Ownership, models []piruntime.ModelEntry, chatgpt *piruntime.ChatGPTToken, mcpFile []byte) error {
	if !filepath.IsAbs(toolsDir) || filepath.Clean(toolsDir) != toolsDir {
		return fmt.Errorf("%w: the tools directory %q is not a clean absolute path", ErrFileCheck, toolsDir)
	}
	auth, err := piruntime.AuthFile(chatgpt)
	if err != nil {
		return fmt.Errorf("piproc: prepare slot %s: %w", slot.Dir, err)
	}
	var modelsFile []byte
	if len(models) > 0 {
		data, err := piruntime.ModelsFile(models)
		if err != nil {
			return fmt.Errorf("piproc: prepare slot %s: %w", slot.Dir, err)
		}
		modelsFile = data
	}
	if err := ensureRootDir(filepath.Dir(slot.Dir), own); err != nil {
		return err
	}
	if err := unlockAgentDir(slot.AgentDir(), own); err != nil {
		return err
	}
	d, err := recreateRootDir(slot.Dir, own)
	if err != nil {
		return err
	}
	err = d.Chown(own.RootUID, own.RuntimeGID)
	if err == nil {
		err = d.Chmod(slotDirMode)
	}
	_ = d.Close()
	if err != nil {
		return fmt.Errorf("piproc: prepare slot %s: %w", slot.Dir, err)
	}
	files := agentFilesFor(modelsFile, mcpFile)
	if err := layAgentDir(slot, toolsDir, own, files); err != nil {
		return err
	}
	if err := resetAuth(slot.AuthDir(), own, auth); err != nil {
		return err
	}
	if err := resetPiHome(slot.Home(), own); err != nil {
		return err
	}
	if err := resetPiTmp(slot.Tmp(), own); err != nil {
		return err
	}
	if err := checkAgentDir(slot, toolsDir, own, files); err != nil {
		return err
	}
	afterSlotPrepared(slot)
	return nil
}

// unlockAgentDir makes a previous holder's agent directory, and every
// directory under it, writable by root again, so the slot can be removed:
// they are read-only once laid out. Each is opened without following a
// link and must be root's; the whole tree lies in directories only root
// can write (the slot is root's, 0755), so nothing in it can be swapped
// for a link between the walk and the change. A missing agent directory
// is nothing to unlock.
func unlockAgentDir(agent string, own Ownership) error {
	if _, err := os.Lstat(agent); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return filepath.WalkDir(agent, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("piproc: unlock %s: %w", path, err)
		}
		if !entry.IsDir() {
			return nil
		}
		d, err := openDirNoFollow(path)
		if err != nil {
			return fmt.Errorf("piproc: unlock %s: %w", path, err)
		}
		defer func() { _ = d.Close() }()
		info, err := d.Stat()
		if uid, _ := owner(info); err != nil || uid != own.RootUID {
			return fmt.Errorf("%w: %s is not root's", ErrFileCheck, path)
		}
		if err := d.Chmod(runtimeOnlyDir); err != nil {
			return fmt.Errorf("piproc: unlock %s: %w", path, err)
		}
		return nil
	})
}

// ensureRootDir creates dir root's (0755) if it is missing, and checks it
// is a directory owned by root that nobody else can write.
func ensureRootDir(dir string, own Ownership) error {
	if err := os.Mkdir(dir, slotDirMode); err != nil && !os.IsExist(err) {
		return fmt.Errorf("piproc: create %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrFileCheck, dir, err)
	}
	if uid, _ := owner(info); !info.IsDir() || uid != own.RootUID || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: %s is not a directory only root can write (owner %d, mode %o)", ErrFileCheck, dir, uid, info.Mode().Perm())
	}
	return nil
}

// layAgentDir makes slot's agent directory, which recreateRootDir's caller
// has just emptied the slot of: bin/rg and bin/fd linking to toolsDir's,
// auth.json linking to the slot's auth file, each of files, everything
// root's, the two directories and the files read-only once filled.
func layAgentDir(slot piruntime.Slot, toolsDir string, own Ownership, files []agentFile) error {
	agent := slot.AgentDir()
	bin := filepath.Join(agent, "bin")
	steps := []func() error{
		func() error { return os.Mkdir(agent, runtimeOnlyDir) },
		func() error { return os.Mkdir(bin, runtimeOnlyDir) },
		func() error { return os.Symlink(filepath.Join(toolsDir, "rg"), filepath.Join(bin, "rg")) },
		func() error { return os.Symlink(filepath.Join(toolsDir, "fd"), filepath.Join(bin, "fd")) },
		func() error { return os.Symlink(slot.AuthPath(), filepath.Join(agent, authFileName)) },
	}
	for _, f := range files {
		steps = append(steps, func() error { return writeAgentFile(filepath.Join(agent, f.name), f, own) })
	}
	for _, link := range []string{filepath.Join(bin, "rg"), filepath.Join(bin, "fd"), filepath.Join(agent, authFileName)} {
		steps = append(steps, func() error { return os.Lchown(link, own.RootUID, own.RuntimeGID) })
	}
	for _, dir := range []string{bin, agent} {
		steps = append(steps,
			func() error { return os.Lchown(dir, own.RootUID, own.RuntimeGID) },
			func() error { return os.Chmod(dir, agentDirMode) })
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return fmt.Errorf("piproc: lay out %s: %w", agent, err)
		}
	}
	return nil
}

// writeAgentFile writes file at path, a file that must not exist yet in
// the agent directory being laid out: root's, the runtime's group's, at
// file's mode.
func writeAgentFile(path string, file agentFile, own Ownership) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(file.data)
	if err == nil {
		err = f.Chown(own.RootUID, own.RuntimeGID)
	}
	if err == nil {
		err = f.Chmod(file.mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// checkAgentDir checks slot's agent directory is exactly what layAgentDir
// makes: a root-owned 0555 directory holding auth.json, a root-owned
// symlink to the slot's auth file, bin/, a root-owned 0555 directory
// holding rg and fd, root-owned symlinks to toolsDir's, and exactly files,
// each a root-owned regular file at its mode holding its bytes byte for
// byte. Anything else in either directory, another owner, mode, target or
// content, refuses: pi reads every file its agent directory holds
// (settings.json, models.json, mcp.json, a skill) as configuration.
func checkAgentDir(slot piruntime.Slot, toolsDir string, own Ownership, files []agentFile) error {
	agent := slot.AgentDir()
	bin := filepath.Join(agent, "bin")
	for _, dir := range []struct {
		path    string
		entries []string
	}{{agent, agentDirEntriesFor(files)}, {bin, agentBinEntries}} {
		info, err := os.Lstat(dir.path)
		if err != nil {
			return fmt.Errorf("%w: agent directory: %w", ErrFileCheck, err)
		}
		uid, _ := owner(info)
		switch {
		case !info.IsDir():
			return fmt.Errorf("%w: %s is not a directory", ErrFileCheck, dir.path)
		case uid != own.RootUID:
			return fmt.Errorf("%w: %s is owned by uid %d, want %d", ErrFileCheck, dir.path, uid, own.RootUID)
		case info.Mode().Perm() != agentDirMode:
			return fmt.Errorf("%w: %s has mode %o, want %o", ErrFileCheck, dir.path, info.Mode().Perm(), agentDirMode)
		}
		entries, err := os.ReadDir(dir.path)
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrFileCheck, dir.path, err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		slices.Sort(names)
		if !slices.Equal(names, dir.entries) {
			return fmt.Errorf("%w: %s holds %v, want exactly %v", ErrFileCheck, dir.path, names, dir.entries)
		}
	}
	for _, link := range []struct{ path, target string }{
		{filepath.Join(agent, authFileName), slot.AuthPath()},
		{filepath.Join(bin, "rg"), filepath.Join(toolsDir, "rg")},
		{filepath.Join(bin, "fd"), filepath.Join(toolsDir, "fd")},
	} {
		info, err := os.Lstat(link.path)
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrFileCheck, link.path, err)
		}
		if uid, _ := owner(info); info.Mode()&fs.ModeSymlink == 0 || uid != own.RootUID {
			return fmt.Errorf("%w: %s is not a symlink owned by uid %d", ErrFileCheck, link.path, own.RootUID)
		}
		got, err := os.Readlink(link.path)
		if err != nil || got != link.target {
			return fmt.Errorf("%w: %s links to %q, want %s", ErrFileCheck, link.path, got, link.target)
		}
	}
	for _, f := range files {
		if err := checkAgentFile(filepath.Join(agent, f.name), f, own); err != nil {
			return err
		}
	}
	return nil
}

// checkAgentFile checks path is a regular file, not a link, owned by root,
// at want's mode, holding exactly want's bytes.
func checkAgentFile(path string, want agentFile, own Ownership) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrFileCheck, path, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrFileCheck, path, err)
	}
	uid, _ := owner(info)
	switch {
	case !info.Mode().IsRegular():
		return fmt.Errorf("%w: %s is not a regular file", ErrFileCheck, path)
	case uid != own.RootUID:
		return fmt.Errorf("%w: %s is owned by uid %d, want %d", ErrFileCheck, path, uid, own.RootUID)
	case info.Mode().Perm() != want.mode:
		return fmt.Errorf("%w: %s has mode %o, want %o", ErrFileCheck, path, info.Mode().Perm(), want.mode)
	}
	got, err := io.ReadAll(io.LimitReader(f, int64(len(want.data))+1))
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrFileCheck, path, err)
	}
	if !bytes.Equal(got, want.data) {
		return fmt.Errorf("%w: %s does not hold the file written for this spawn", ErrFileCheck, path)
	}
	return nil
}
