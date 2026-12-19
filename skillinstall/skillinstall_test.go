package skillinstall

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func skill(t *testing.T, body string) Skill {
	t.Helper()
	return Skill{
		Name:     "tool",
		Content:  "---\nname: tool\nmetadata:\n  discobox:\n    skill: tool\n---\n" + body,
		Owns:     OwnedBy("discobox", "tool"),
		LockFile: filepath.Join(t.TempDir(), "lock"),
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallReplaceAndRemove(t *testing.T) {
	dir := t.TempDir()
	targets := []Target{{Dir: filepath.Join(dir, "a")}, {Dir: filepath.Join(dir, "b")}}
	var out strings.Builder
	if err := Apply(skill(t, "one\n"), targets, true, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "Installed ") != 2 {
		t.Fatalf("out = %q", out.String())
	}
	if got := read(t, filepath.Join(dir, "a", "tool", FileName)); !strings.HasSuffix(got, "one\n") {
		t.Fatalf("a = %q", got)
	}

	out.Reset()
	if err := Apply(skill(t, "one\n"), targets, true, &out); err != nil || out.Len() != 0 {
		t.Fatalf("the same again = %v, %q", err, out.String())
	}

	out.Reset()
	if err := Apply(skill(t, "two\n"), targets, true, &out); err != nil || strings.Count(out.String(), "Installed ") != 2 {
		t.Fatalf("an update = %v, %q", err, out.String())
	}
	if got := read(t, filepath.Join(dir, "b", "tool", FileName)); !strings.HasSuffix(got, "two\n") {
		t.Fatalf("b = %q", got)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "a"))
	if len(entries) != 1 {
		t.Fatalf("left behind: %v", entries)
	}

	out.Reset()
	if err := Apply(skill(t, ""), targets, false, &out); err != nil || strings.Count(out.String(), "Removed ") != 2 {
		t.Fatalf("remove = %v, %q", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "a", "tool")); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
	out.Reset()
	if err := Apply(skill(t, ""), targets, false, &out); err != nil || out.Len() != 0 {
		t.Fatalf("remove again = %v, %q", err, out.String())
	}
}

func TestSomeoneElsesSkillIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	theirs := filepath.Join(dir, "tool", FileName)
	if err := os.MkdirAll(filepath.Dir(theirs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(theirs, []byte("---\nname: tool\n---\nmine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, install := range []bool{true, false} {
		if err := Apply(skill(t, "x\n"), []Target{{Dir: dir}}, install, &out); err == nil || !strings.Contains(err.Error(), "not this program's") {
			t.Fatalf("install=%v: %v", install, err)
		}
	}
	if got := read(t, theirs); got != "---\nname: tool\n---\nmine\n" {
		t.Fatalf("theirs = %q", got)
	}
}

func TestAStoppedInstallIsRecovered(t *testing.T) {
	dir := t.TempDir()
	s := skill(t, "old\n")
	prev := filepath.Join(dir, ".tool"+previousSuffix, FileName)
	if err := os.MkdirAll(filepath.Dir(prev), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prev, []byte(s.Content), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := Apply(skill(t, "new\n"), []Target{{Dir: dir}}, true, &out); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, "tool", FileName)); !strings.HasSuffix(got, "new\n") {
		t.Fatalf("got %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("left behind: %v", entries)
	}
}

func TestOneDirectoryTwiceChangesOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a symlink needs a privilege on Windows")
	}
	dir := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := Apply(skill(t, "x\n"), []Target{{Dir: dir}, {Dir: alias}}, true, &out); err != nil || strings.Count(out.String(), "Installed ") != 1 {
		t.Fatalf("%v, %q", err, out.String())
	}
}

func TestOwnedBy(t *testing.T) {
	owns := OwnedBy("discobox", "tool")
	for content, want := range map[string]bool{
		"---\nmetadata:\n  discobox:\n    skill: tool\n---\nx":  true,
		"---\nmetadata:\n  discobox:\n    skill: other\n---\nx": false,
		"---\nname: tool\n---\nx":                               false,
		"no front matter":                                       false,
		"#---\n# metadata: {discobox: {skill: tool}}\n#---\n":   false,
	} {
		if owns([]byte(content)) != want {
			t.Errorf("%q: want %v", content, want)
		}
	}
}

func TestBadNames(t *testing.T) {
	for _, name := range []string{"", ".", "..", "a/b"} {
		s := skill(t, "")
		s.Name = name
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Change(root, s, true); err == nil {
			t.Errorf("%q installed", name)
		}
		_ = root.Close()
	}
}

func TestPrintable(t *testing.T) {
	if got := Printable("a\x1b[2Jb"); got != `a\x1b[2Jb` {
		t.Fatalf("got %q", got)
	}
}

func TestAProjectTargetIsInsideTheWorktree(t *testing.T) {
	project := t.TempDir()
	var out strings.Builder
	if err := Apply(skill(t, "x\n"), []Target{{Project: project, Dir: filepath.Join(".claude", "skills")}}, true, &out); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(project, ".claude", "skills", "tool", FileName)); !strings.HasSuffix(got, "x\n") {
		t.Fatalf("got %q", got)
	}
	if want := "Installed " + filepath.Join(project, ".claude", "skills", "tool") + "\n"; out.String() != want {
		t.Fatalf("out = %q, want %q", out.String(), want)
	}
}
