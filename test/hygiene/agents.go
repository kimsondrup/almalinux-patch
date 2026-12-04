package hygiene

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// skillLinks returns what is wrong with the links Claude Code reads root's
// skills through, a sentence for each problem, or nil.
//
// A skill's one copy is .agents/skills/<name>, where GitHub Copilot reads it.
// Claude Code reads only .claude/skills/, so each skill has an entry there: a
// relative symlink to ../../.agents/skills/<name>. It is a link for each
// skill, not one for the directory, because a link for each skill is what
// Claude Code's documentation describes; the cost is that a new skill needs a
// link of its own, which is what this check asks for.
func skillLinks(root string) []string {
	names, problems := skills(root)

	links := filepath.Join(root, ".claude", "skills")
	if fi, err := os.Lstat(links); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return append(problems, ".claude/skills is a link: make it a directory holding a link for each skill")
	}
	for _, name := range names {
		problems = append(problems, link(root, name)...)
	}

	// A link with no skill behind it is a skill renamed or removed without
	// its link.
	entries, err := os.ReadDir(links)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		problems = append(problems, err.Error())
	}
	for _, e := range entries {
		if !slices.Contains(names, e.Name()) {
			problems = append(problems, fmt.Sprintf(".claude/skills/%s has no .agents/skills/%s behind it", e.Name(), e.Name()))
		}
	}

	return append(problems, gitModes(root)...)
}

// skills returns the names of the directories in root's .agents/skills, and
// a problem for anything else there and for no skill at all.
func skills(root string) (names, problems []string) {
	entries, err := os.ReadDir(filepath.Join(root, ".agents", "skills"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, []string{"there is no .agents/skills/, where each skill's one copy lives"}
	}
	if err != nil {
		return nil, []string{err.Error()}
	}
	for _, e := range entries {
		if !e.IsDir() {
			problems = append(problems, fmt.Sprintf(".agents/skills/%s is not a directory: a skill is a directory holding SKILL.md", e.Name()))
			continue
		}
		names = append(names, e.Name())
	}
	if len(names) == 0 {
		problems = append(problems, ".agents/skills/ holds no skill")
	}
	return names, problems
}

// link returns what is wrong with the entry .claude/skills/<name>, which
// must be a symlink to exactly ../../.agents/skills/<name>.
func link(root, name string) []string {
	rel := path.Join(".claude/skills", name)
	want := path.Join("../../.agents/skills", name)
	p := filepath.Join(root, filepath.FromSlash(rel))

	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return []string{fmt.Sprintf("%s is missing: make it a symlink to %s", rel, want)}
	case err != nil:
		return []string{err.Error()}
	case fi.Mode()&fs.ModeSymlink == 0 && fi.IsDir():
		return []string{fmt.Sprintf("%s is a directory, a second copy of the skill: make it a symlink to %s", rel, want)}
	case fi.Mode()&fs.ModeSymlink == 0:
		// What a checkout without symlinks (Windows, git's
		// core.symlinks=false) writes for a link: the target as text.
		return []string{fmt.Sprintf("%s is a regular file, as a checkout without symlinks (core.symlinks=false) writes a link: make it a symlink to %s", rel, want)}
	}

	target, err := os.Readlink(p)
	switch {
	case err != nil:
		return []string{err.Error()}
	case filepath.IsAbs(target):
		return []string{fmt.Sprintf("%s is a link to the absolute path %s, which is in this clone only: make it a link to %s", rel, target, want)}
	case target != want:
		return []string{fmt.Sprintf("%s is a link to %s, not %s", rel, target, want)}
	}
	return nil
}

// gitModes returns what is wrong with how git's index records
// .claude/skills: each entry as a symlink (mode 120000) and nothing under
// it. A link staged as something else commits that instead, and the working
// tree, which the other checks read, does not show it. It checks nothing
// where root is not a git working tree; a link that is not staged has no
// mode to check yet.
func gitModes(root string) []string {
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return nil
	}
	out, err := exec.Command("git", "-C", root, "ls-files", "--stage", "-z", "--", ".claude/skills").Output()
	if err != nil {
		return []string{fmt.Sprintf("listing git's index of .claude/skills: %v", err)}
	}

	var problems []string
	copied := map[string]bool{}
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		// <mode> <object> <stage>TAB<path>
		meta, file, ok := strings.Cut(entry, "\t")
		mode, _, _ := strings.Cut(meta, " ")
		if !ok {
			return append(problems, fmt.Sprintf("unexpected entry in git's index: %q", entry))
		}
		name, _, nested := strings.Cut(strings.TrimPrefix(file, ".claude/skills/"), "/")
		switch {
		case nested:
			if !copied[name] {
				copied[name] = true
				problems = append(problems, fmt.Sprintf("git records files under .claude/skills/%s/, a second copy of the skill: stage the symlink instead", name))
			}
		case mode != "120000":
			problems = append(problems, fmt.Sprintf("git records %s with mode %s, not 120000, a symlink: stage the symlink again", file, mode))
		}
	}
	return problems
}

// skillName is a name the Agent Skills specification allows: lowercase
// letters and digits, with single hyphens between them.
var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// skillFrontMatter returns what is wrong with the front matter of each
// skill's SKILL.md against the Agent Skills specification
// (https://agentskills.io/specification), the format Claude Code and GitHub
// Copilot read: a name of 1 to 64 lowercase letters, digits and
// hyphens, equal to the skill's directory, and a description of 1 to 1024
// characters, which is what an agent reads to decide whether to load it.
func skillFrontMatter(root string) []string {
	names, _ := skills(root) // skillLinks reports what is wrong in the directory itself
	var problems []string
	for _, name := range names {
		rel := path.Join(".agents/skills", name, "SKILL.md")
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, fmt.Sprintf("%s is missing: a skill is a directory holding SKILL.md", rel))
			continue
		}
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		front, ok := frontMatter(string(b))
		if !ok {
			problems = append(problems, fmt.Sprintf("%s does not start with front matter: a line ---, YAML, and a line ---", rel))
			continue
		}
		var fm struct {
			Name        string `yaml:"name"`
			Description string `yaml:"description"`
		}
		if err := yaml.Unmarshal([]byte(front), &fm); err != nil {
			problems = append(problems, fmt.Sprintf("%s: front matter: %v", rel, err))
			continue
		}

		switch {
		case fm.Name == "":
			problems = append(problems, fmt.Sprintf("%s has no name", rel))
		case !skillName.MatchString(fm.Name) || len(fm.Name) > 64:
			problems = append(problems, fmt.Sprintf("%s: name %q is not 1 to 64 lowercase letters and digits with single hyphens between them", rel, fm.Name))
		}
		if fm.Name != "" && fm.Name != name {
			problems = append(problems, fmt.Sprintf("%s: name %q is not its directory's name, %q", rel, fm.Name, name))
		}
		switch n := utf8.RuneCountInString(fm.Description); {
		case strings.TrimSpace(fm.Description) == "":
			problems = append(problems, fmt.Sprintf("%s has no description", rel))
		case n > 1024:
			problems = append(problems, fmt.Sprintf("%s: the description has %d characters, more than 1024", rel, n))
		}
	}
	return problems
}

// frontMatter returns the YAML between a first line --- and the next line
// ---, and whether there was such a block.
func frontMatter(s string) (string, bool) {
	lines := strings.SplitAfter(s, "\n")
	if strings.TrimRight(lines[0], "\r\n") != "---" {
		return "", false
	}
	for i, l := range lines[1:] {
		if strings.TrimRight(l, "\r\n") == "---" {
			return strings.Join(lines[1:i+1], ""), true
		}
	}
	return "", false
}

// agentsMD returns what is wrong with root's instructions to agents: one
// file, AGENTS.md, which GitHub Copilot reads, and a CLAUDE.md that imports
// it, as Claude Code reads CLAUDE.md.
func agentsMD(root string) []string {
	var problems []string
	b, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		problems = append(problems, "AGENTS.md is missing")
	case err != nil:
		problems = append(problems, err.Error())
	case strings.TrimSpace(string(b)) == "":
		problems = append(problems, "AGENTS.md is empty")
	}

	b, err = os.ReadFile(filepath.Join(root, "CLAUDE.md"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		problems = append(problems, "CLAUDE.md is missing: make it a line @AGENTS.md, the import Claude Code reads AGENTS.md through")
	case err != nil:
		problems = append(problems, err.Error())
	case !slices.ContainsFunc(strings.Split(string(b), "\n"), func(l string) bool { return strings.TrimSpace(l) == "@AGENTS.md" }):
		problems = append(problems, "CLAUDE.md has no line @AGENTS.md, the import Claude Code reads AGENTS.md through")
	}
	return problems
}
