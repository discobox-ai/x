// Package skillinstall installs and removes a program's agent skill: one
// SKILL.md the program carries, copied into the skills directories agents
// read (.claude/skills, .agents/skills), in a user's home or at a git
// worktree's root.
//
// It only ever replaces or removes a copy it recognizes as the program's own
// (Skill.Owns), never a skill of the same name someone else wrote. A copy is
// written whole under a private name and renamed into place, and a run
// stopped between the renames is recovered by the next, so an agent never
// reads half a skill. One lock serializes every run of the program, across
// directories and aliases of one directory.
package skillinstall

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/discobox-ai/x/filelock"
	"github.com/discobox-ai/x/frontmatter"
	"github.com/discobox-ai/x/fsdurable"
	"github.com/discobox-ai/x/gitutil"
	"gopkg.in/yaml.v3"
)

// FileName is a skill's file in its directory.
const FileName = "SKILL.md"

// MaxBytes is the largest SKILL.md read to recognize a copy.
const MaxBytes = 1 << 20

// Skill is one program's skill.
type Skill struct {
	// Name is the skill's directory: <skills dir>/<Name>/SKILL.md.
	Name string
	// Content is the SKILL.md to install.
	Content string
	// Owns reports whether an installed SKILL.md is this program's, so it
	// may be replaced or removed. OwnedBy gives the usual check.
	Owns func(content []byte) bool
	// LockFile serializes installs and removals, in the user's home rather
	// than in a checkout, where it would be a file git sees.
	LockFile string
}

// OwnedBy recognizes a SKILL.md whose front matter has metadata.<key>.skill
// equal to name: `metadata: {discobox: {skill: discobox-monitor}}`. It reads
// only plain `---` front matter; another skill's file may hold anything.
func OwnedBy(key, name string) func([]byte) bool {
	return func(content []byte) bool {
		parsed, err := frontmatter.Parse(content)
		if err != nil || parsed.Delimiter != frontmatter.DelimiterPlain || parsed.HasShebang {
			return false
		}
		var header struct {
			Metadata map[string]struct {
				Skill string `yaml:"skill"`
			} `yaml:"metadata"`
		}
		return yaml.Unmarshal(parsed.Meta, &header) == nil && header.Metadata[key].Skill == name
	}
}

// Directories are the skills directories under root, a home or a worktree.
func Directories(root string) []string {
	return []string{filepath.Join(root, ".claude", "skills"), filepath.Join(root, ".agents", "skills")}
}

// Target is one skills directory: Dir alone, or Dir inside the worktree
// Project, opened from the worktree's root so a link within it resolves.
type Target struct {
	Project string
	Dir     string
}

// Path is where the skill's directory is under t.
func (t Target) Path(name string) string { return filepath.Join(t.Project, t.Dir, name) }

// Scopes are what Targets takes.
const (
	ScopeUser    = "user"
	ScopeProject = "project"
)

// Targets are the skills directories to change: dirs when given, else the
// scope's: "user", the home's (Directories(home)); "project", the git
// worktree's around the working directory.
func Targets(ctx context.Context, scope string, dirs []string) ([]Target, error) {
	if len(dirs) > 0 {
		var out []Target
		for _, dir := range dirs {
			if strings.TrimSpace(dir) == "" {
				return nil, errors.New("--dir needs a directory")
			}
			abs, err := filepath.Abs(dir)
			if err != nil {
				return nil, err
			}
			out = append(out, Target{Dir: abs})
		}
		return out, nil
	}
	switch scope {
	case "", ScopeUser:
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		var out []Target
		for _, dir := range Directories(home) {
			out = append(out, Target{Dir: dir})
		}
		return out, nil
	case ScopeProject:
		root, err := gitutil.Root(ctx, ".")
		if err != nil {
			return nil, fmt.Errorf("--scope project needs a git worktree: %w", err)
		}
		var out []Target
		for _, dir := range Directories("") {
			out = append(out, Target{Project: root, Dir: dir})
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown scope %q (user or project)", scope)
}

// Apply installs the skill in every target (install) or removes it, and
// writes "Installed PATH" or "Removed PATH" to out for each it changed. Two
// targets that are one directory change once. It goes on past a target that
// fails and returns every failure.
func Apply(s Skill, targets []Target, install bool, out io.Writer) error {
	var errs []error
	var seen []fs.FileInfo
	for _, target := range targets {
		path := Printable(target.Path(s.Name))
		dir, err := open(target, install)
		if err == nil && dir == nil {
			continue
		}
		changed := false
		if err == nil {
			var info fs.FileInfo
			info, err = dir.Stat(".")
			if err == nil && !slices.ContainsFunc(seen, func(o fs.FileInfo) bool { return os.SameFile(info, o) }) {
				seen = append(seen, info)
				changed, err = Change(dir, s, install)
			}
			_ = dir.Close()
		}
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %s", path, Printable(err.Error())))
		case changed && install:
			fmt.Fprintf(out, "Installed %s\n", path)
		case changed:
			fmt.Fprintf(out, "Removed %s\n", path)
		}
	}
	return errors.Join(errs...)
}

// open is t's directory, made when installing; nil, nil when removing from
// one that isn't there.
func open(t Target, install bool) (*os.Root, error) {
	opened := func(root *os.Root, dir string) (*os.Root, error) {
		if install {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
		}
		d, err := root.OpenRoot(dir)
		if !install && errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return d, err
	}
	if t.Project == "" {
		if install {
			if err := os.MkdirAll(t.Dir, 0o755); err != nil {
				return nil, err
			}
		}
		d, err := os.OpenRoot(t.Dir)
		if !install && errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return d, err
	}
	project, err := os.OpenRoot(t.Project)
	if err != nil {
		return nil, err
	}
	defer project.Close()
	return opened(project, t.Dir)
}

const (
	previousSuffix = ".previous"
	stagePrefix    = ".stage-"
	trashPrefix    = ".removed-"
)

// Change installs s into the skills directory dir, or removes it, and
// reports whether anything changed. A directory of s's name that isn't
// s's own (Owns) is an error, and is left as it is.
func Change(dir *os.Root, s Skill, install bool) (bool, error) {
	if s.Name == "" || strings.ContainsAny(s.Name, `/\`) || s.Name == "." || s.Name == ".." {
		return false, fmt.Errorf("bad skill name %q", s.Name)
	}
	if s.LockFile != "" {
		if err := os.MkdirAll(filepath.Dir(s.LockFile), 0o755); err != nil {
			return false, err
		}
		lock, err := filelock.Acquire(s.LockFile)
		if err != nil {
			return false, err
		}
		defer func() { _ = lock.Release() }()
	}
	name, previous := s.Name, "."+s.Name+previousSuffix
	exists, owned, err := inspect(dir, name, s.Owns)
	if err != nil {
		return false, err
	}
	if exists && !owned {
		return false, fmt.Errorf("%s is not this program's skill: left as it is", name)
	}
	// A run stopped between an install's two renames left the old copy
	// here: put it back, or drop it.
	prev, prevOwned, err := inspect(dir, previous, s.Owns)
	if err != nil {
		return false, err
	}
	if prev {
		if !prevOwned {
			return false, fmt.Errorf("%s is not this program's skill: left as it is", previous)
		}
		if install && !exists {
			if err := dir.Rename(previous, name); err != nil {
				return false, err
			}
			exists = true
		} else if err := removeTree(dir, name, previous); err != nil {
			return false, err
		}
	}
	if !install {
		if !exists {
			return prev, nil
		}
		return true, removeTree(dir, name, name)
	}
	if exists {
		if same, err := sameContent(dir, name, s.Content); err != nil || same {
			return false, err
		}
	}

	// Stage the whole copy under a private name: only the owned previous
	// copy is ever recovered, so a stop while staging leaves nothing a later
	// run trusts.
	next := "." + name + stagePrefix + rand.Text()
	if err := dir.Mkdir(next, 0o755); err != nil {
		return false, err
	}
	defer func() { _ = dir.RemoveAll(next) }()
	file, err := fsdurable.CreateIn(dir, filepath.Join(next, FileName), 0o644)
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Discard() }()
	if _, err := io.WriteString(file, s.Content); err != nil {
		return false, err
	}
	if err := file.Commit(); err != nil {
		return false, err
	}
	if exists {
		if err := dir.Rename(name, previous); err != nil {
			return false, err
		}
		if err := fsdurable.SyncIn(dir, "."); err != nil {
			return false, err
		}
	}
	if err := dir.Rename(next, name); err != nil {
		if exists {
			return false, errors.Join(err, dir.Rename(previous, name))
		}
		return false, err
	}
	if err := fsdurable.SyncIn(dir, "."); err != nil {
		return false, err
	}
	if exists {
		return true, removeTree(dir, name, previous)
	}
	return true, nil
}

// inspect reports whether name is in dir, and whether it is a directory
// whose SKILL.md owns recognizes. A link in place of either is never owned.
func inspect(dir *os.Root, name string, owns func([]byte) bool) (exists, owned bool, err error) {
	info, err := dir.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil || !info.IsDir() {
		return err == nil, false, err
	}
	content, ok, err := readSkill(dir, name)
	if err != nil || !ok {
		return true, false, err
	}
	return true, owns != nil && owns(content), nil
}

// readSkill is name/SKILL.md, when it is a regular file of at most MaxBytes.
func readSkill(dir *os.Root, name string) ([]byte, bool, error) {
	marker := filepath.Join(name, FileName)
	info, err := dir.Lstat(marker)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxBytes {
		return nil, false, err
	}
	f, err := dir.Open(marker)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	content, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	return content, err == nil, err
}

// sameContent reports whether name holds only a SKILL.md that is content.
func sameContent(dir *os.Root, name, content string) (bool, error) {
	got, ok, err := readSkill(dir, name)
	if err != nil || !ok || string(got) != content {
		return false, err
	}
	d, err := dir.Open(name)
	if err != nil {
		return false, err
	}
	defer d.Close()
	entries, err := d.ReadDir(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return len(entries) == 1, nil
}

// removeTree renames name out of the way and then removes it, so a stop
// midway leaves no half-removed skill under a name an agent reads.
func removeTree(dir *os.Root, skill, name string) error {
	trash := "." + skill + trashPrefix + rand.Text()
	if err := dir.Rename(name, trash); err != nil {
		return err
	}
	if err := fsdurable.SyncIn(dir, "."); err != nil {
		return err
	}
	return dir.RemoveAll(trash)
}

// Printable is s with control characters escaped, for a path or an error
// printed to a terminal.
func Printable(s string) string {
	if !strings.ContainsFunc(s, unicode.IsControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			fmt.Fprintf(&b, "\\x%02x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
