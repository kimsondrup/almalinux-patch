package hygiene

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRepository runs the checks on this repository.
func TestRepository(t *testing.T) {
	root := filepath.Join("..", "..")
	for name, check := range map[string]func(string) []string{
		"skill links":        skillLinks,
		"skill front matter": skillFrontMatter,
		"AGENTS.md":          agentsMD,
	} {
		t.Run(name, func(t *testing.T) {
			for _, p := range check(root) {
				t.Error(p)
			}
		})
	}
}

// The fixtures below start from good, a repository with one skill, a, that
// passes every check, and break it in one way each.

func TestSkillLinks(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, root string)
		want  []string // a part of each problem, in order
	}{
		{"good", func(*testing.T, string) {}, nil},
		{"two skills", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/b/SKILL.md", skill("b"))
			symlink(t, root, ".claude/skills/b", "../../.agents/skills/b")
		}, nil},
		{"no skills directory", func(t *testing.T, root string) {
			remove(t, root, ".agents")
			remove(t, root, ".claude/skills/a")
		}, []string{"there is no .agents/skills/"}},
		{"no skill", func(t *testing.T, root string) {
			remove(t, root, ".agents/skills/a")
			remove(t, root, ".claude/skills/a")
		}, []string{".agents/skills/ holds no skill"}},
		{"a file among the skills", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/README.md", "# Skills\n")
		}, []string{".agents/skills/README.md is not a directory"}},
		{"no link", func(t *testing.T, root string) {
			remove(t, root, ".claude/skills/a")
		}, []string{".claude/skills/a is missing: make it a symlink to ../../.agents/skills/a"}},
		{"no .claude at all", func(t *testing.T, root string) {
			remove(t, root, ".claude")
		}, []string{".claude/skills/a is missing"}},
		{"flattened by a checkout without symlinks", func(t *testing.T, root string) {
			remove(t, root, ".claude/skills/a")
			write(t, root, ".claude/skills/a", "../../.agents/skills/a")
		}, []string{".claude/skills/a is a regular file"}},
		{"copied", func(t *testing.T, root string) {
			remove(t, root, ".claude/skills/a")
			write(t, root, ".claude/skills/a/SKILL.md", skill("a"))
		}, []string{".claude/skills/a is a directory, a second copy of the skill"}},
		{"absolute", func(t *testing.T, root string) {
			remove(t, root, ".claude/skills/a")
			symlink(t, root, ".claude/skills/a", filepath.Join(root, ".agents/skills/a"))
		}, []string{".claude/skills/a is a link to the absolute path /"}},
		{"to another skill", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/b/SKILL.md", skill("b"))
			symlink(t, root, ".claude/skills/b", "../../.agents/skills/a")
		}, []string{".claude/skills/b is a link to ../../.agents/skills/a, not ../../.agents/skills/b"}},
		{"one level short", func(t *testing.T, root string) {
			remove(t, root, ".claude/skills/a")
			symlink(t, root, ".claude/skills/a", "../.agents/skills/a")
		}, []string{".claude/skills/a is a link to ../.agents/skills/a, not ../../.agents/skills/a"}},
		{"left behind by a rename", func(t *testing.T, root string) {
			symlink(t, root, ".claude/skills/old", "../../.agents/skills/old")
		}, []string{".claude/skills/old has no .agents/skills/old behind it"}},
		{"one link for the directory", func(t *testing.T, root string) {
			remove(t, root, ".claude/skills")
			symlink(t, root, ".claude/skills", "../.agents/skills")
		}, []string{".claude/skills is a link"}},
		{"staged, not committed", func(t *testing.T, root string) {
			git(t, root, "init", "-q")
			git(t, root, "add", "-A")
		}, nil},
		{"in git, not staged", func(t *testing.T, root string) {
			git(t, root, "init", "-q")
		}, nil},
		{"staged as a file, fixed on disk", func(t *testing.T, root string) {
			remove(t, root, ".claude/skills/a")
			write(t, root, ".claude/skills/a", "../../.agents/skills/a")
			git(t, root, "init", "-q")
			git(t, root, "add", "-A")
			remove(t, root, ".claude/skills/a")
			symlink(t, root, ".claude/skills/a", "../../.agents/skills/a")
		}, []string{"git records .claude/skills/a with mode 100644, not 120000"}},
		{"staged as a copy, fixed on disk", func(t *testing.T, root string) {
			remove(t, root, ".claude/skills/a")
			write(t, root, ".claude/skills/a/SKILL.md", skill("a"))
			write(t, root, ".claude/skills/a/go.md", "# Go\n")
			git(t, root, "init", "-q")
			git(t, root, "add", "-A")
			remove(t, root, ".claude/skills/a")
			symlink(t, root, ".claude/skills/a", "../../.agents/skills/a")
		}, []string{"git records files under .claude/skills/a/, a second copy"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := good(t)
			c.setup(t, root)
			match(t, skillLinks(root), c.want)
		})
	}
}

func TestSkillFrontMatter(t *testing.T) {
	long := strings.Repeat("a", 65)
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, root string)
		want  []string // a part of each problem, in order
	}{
		{"good", func(*testing.T, string) {}, nil},
		{"a folded description", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", `---
name: a
description: >-
  Does a,
  and more.
---
`)
		}, nil},
		{"CRLF line ends", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", "---\r\nname: a\r\ndescription: Does a.\r\n---\r\n")
		}, nil},
		{"no SKILL.md", func(t *testing.T, root string) {
			remove(t, root, ".agents/skills/a/SKILL.md")
		}, []string{".agents/skills/a/SKILL.md is missing"}},
		{"no front matter", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", `# A

name: a
`)
		}, []string{".agents/skills/a/SKILL.md does not start with front matter"}},
		{"front matter not closed", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", `---
name: a
description: Does a.
`)
		}, []string{".agents/skills/a/SKILL.md does not start with front matter"}},
		{"empty", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", "")
		}, []string{".agents/skills/a/SKILL.md does not start with front matter"}},
		{"not YAML", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", `---
name: a
description: [Does a.
---
`)
		}, []string{".agents/skills/a/SKILL.md: front matter: yaml: "}},
		{"no name", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", `---
description: Does a.
---
`)
		}, []string{".agents/skills/a/SKILL.md has no name"}},
		{"name is not the directory's", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", skill("b"))
		}, []string{`.agents/skills/a/SKILL.md: name "b" is not its directory's name, "a"`}},
		{"upper case", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/Run-It/SKILL.md", skill("Run-It"))
		}, []string{`name "Run-It" is not 1 to 64 lowercase`}},
		{"two hyphens", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/run--it/SKILL.md", skill("run--it"))
		}, []string{`name "run--it" is not 1 to 64 lowercase`}},
		{"a hyphen first", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/-run/SKILL.md", skill("-run"))
		}, []string{`name "-run" is not 1 to 64 lowercase`}},
		{"65 characters", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/"+long+"/SKILL.md", skill(long))
		}, []string{`name "` + long + `" is not 1 to 64 lowercase`}},
		{"64 characters", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/"+long[1:]+"/SKILL.md", skill(long[1:]))
		}, nil},
		{"no description", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", `---
name: a
---
`)
		}, []string{".agents/skills/a/SKILL.md has no description"}},
		{"a blank description", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", `---
name: a
description: '  '
---
`)
		}, []string{".agents/skills/a/SKILL.md has no description"}},
		{"a description of 1025 characters", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", fmt.Sprintf(`---
name: a
description: %s
---
`, strings.Repeat("d", 1025)))
		}, []string{".agents/skills/a/SKILL.md: the description has 1025 characters, more than 1024"}},
		{"a description of 1024 characters in more bytes", func(t *testing.T, root string) {
			write(t, root, ".agents/skills/a/SKILL.md", fmt.Sprintf(`---
name: a
description: %s
---
`, strings.Repeat("ø", 1024)))
		}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := good(t)
			c.setup(t, root)
			match(t, skillFrontMatter(root), c.want)
		})
	}
}

func TestAgentsMD(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, root string)
		want  []string // a part of each problem, in order
	}{
		{"good", func(*testing.T, string) {}, nil},
		{"no AGENTS.md", func(t *testing.T, root string) {
			remove(t, root, "AGENTS.md")
		}, []string{"AGENTS.md is missing"}},
		{"a blank AGENTS.md", func(t *testing.T, root string) {
			write(t, root, "AGENTS.md", "\n \n")
		}, []string{"AGENTS.md is empty"}},
		{"no CLAUDE.md", func(t *testing.T, root string) {
			remove(t, root, "CLAUDE.md")
		}, []string{"CLAUDE.md is missing"}},
		{"CLAUDE.md without the import", func(t *testing.T, root string) {
			write(t, root, "CLAUDE.md", `# CLAUDE.md

Read AGENTS.md.
`)
		}, []string{"CLAUDE.md has no line @AGENTS.md"}},
		{"the import among other lines", func(t *testing.T, root string) {
			write(t, root, "CLAUDE.md", "# CLAUDE.md\r\n\r\nShared with every agent:\r\n\r\n@AGENTS.md\r\n")
		}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := good(t)
			c.setup(t, root)
			match(t, agentsMD(root), c.want)
		})
	}
}

// good returns the root of a new repository that passes every check: one
// skill, a, linked for Claude Code, and a CLAUDE.md that imports AGENTS.md.
func good(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write(t, root, ".agents/skills/a/SKILL.md", skill("a"))
	symlink(t, root, ".claude/skills/a", "../../.agents/skills/a")
	write(t, root, "AGENTS.md", "# Working agreement\n")
	write(t, root, "CLAUDE.md", "@AGENTS.md\n")
	return root
}

// skill returns a SKILL.md for the skill name.
func skill(name string) string {
	return fmt.Sprintf(`---
name: %s
description: Does %s.
---

# %s
`, name, name, name)
}

// match fails t unless got holds a problem for each of want, in order, each
// containing its want, and nothing else.
func match(t *testing.T, got, want []string) {
	t.Helper()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(got); i++ {
		ok = strings.Contains(got[i], want[i])
	}
	switch {
	case ok:
	case len(want) == 0:
		t.Errorf("got the problems\n\t%s\nwant none", strings.Join(got, "\n\t"))
	default:
		t.Errorf("got the problems\n\t%s\nwant one containing each of\n\t%s",
			strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, root, rel, target string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
}

// git runs git in root, without the user's or the system's configuration,
// which could change what it stages (core.symlinks, for one).
func git(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}
