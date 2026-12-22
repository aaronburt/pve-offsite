package comments

import (
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var hashFiles = regexp.MustCompile(`(\.(ya?ml|sh|toml|conf)|Dockerfile|\.dockerignore|\.gitignore)$`)

func inGo(source []byte) []int {
	var found []int
	files := token.NewFileSet()
	file := files.AddFile("", files.Base(), len(source))
	var tokens scanner.Scanner
	tokens.Init(file, source, nil, scanner.ScanComments)
	for {
		position, kind, text := tokens.Scan()
		if kind == token.EOF {
			return found
		}
		if kind == token.COMMENT && !strings.HasPrefix(text, "//go:") {
			found = append(found, files.Position(position).Line)
		}
	}
}

func inHashFile(source []byte) []int {
	var found []int
	for index, line := range strings.Split(string(source), "\n") {
		if index == 0 && strings.HasPrefix(line, "#!") {
			continue
		}
		quote := rune(0)
		previous := ' '
		for _, character := range line {
			if quote == 0 && character == '#' && strings.ContainsRune(" \t", previous) {
				found = append(found, index+1)
				break
			}
			if quote == 0 && strings.ContainsRune(`'"`, character) {
				quote = character
			} else if character == quote {
				quote = 0
			}
			previous = character
		}
	}
	return found
}

func TestRepositoryHasNoComments(t *testing.T) {
	checked := 0
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		check := inHashFile
		if strings.HasSuffix(path, ".go") {
			check = inGo
		} else if !hashFiles.MatchString(path) {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		checked++
		for _, line := range check(source) {
			t.Errorf("%s:%d has a comment", strings.TrimPrefix(path, "../../"), line)
		}
		return nil
	})
	if err != nil || checked < 10 {
		t.Fatalf("checked %d files: %v", checked, err)
	}
}

func TestCommentsAreFound(t *testing.T) {
	for source, want := range map[string]int{
		"package a\n// note\n":                    1,
		"package a\nvar b = 1 // note\n":          1,
		"package a\n/* note */\n":                 1,
		"package a\n//go:embed b\nvar c string\n": 0,
		"package a\nvar b = \"// text\"\n":        0,
	} {
		if got := len(inGo([]byte(source))); got != want {
			t.Errorf("found %d comments in %q, want %d", got, source, want)
		}
	}
	for source, want := range map[string]int{
		"# note\n":                 1,
		"a: 1\n  # note\n":         1,
		"a: 1 # note\n":            1,
		"a: \"b\" # note\n":        1,
		"#!/bin/sh\necho ${a#b}\n": 0,
		"a = \"b # c\"\n":          0,
	} {
		if got := len(inHashFile([]byte(source))); got != want {
			t.Errorf("found %d comments in %q, want %d", got, source, want)
		}
	}
}
