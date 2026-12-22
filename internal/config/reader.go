package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

var variable = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

type problem struct {
	line int
	path string
	text string
}

type reader struct {
	lines    map[string]int
	problems []problem
}

type section struct {
	*reader
	name   string
	values map[string]any
	known  map[string]bool
}

func parse(data []byte) (*section, error) {
	values := map[string]any{}
	if err := toml.Unmarshal(data, &values); err != nil {
		var syntax *toml.DecodeError
		if errors.As(err, &syntax) {
			line, column := syntax.Position()
			return nil, fmt.Errorf("line %d, column %d: this is not valid TOML; check for missing quotes and for names used twice", line, column)
		}
		return nil, errors.New("this is not valid TOML; check for names used twice")
	}
	return newSection(&reader{lines: lineNumbers(data)}, "", values), nil
}

func lineNumbers(data []byte) map[string]int {
	lines := map[string]int{}
	tables := map[string]int{}
	table := ""
	var parser unstable.Parser
	parser.Reset(data)
	for parser.NextExpression() {
		expression := parser.Expression()
		line := 0
		path := ""
		if expression.Kind == unstable.KeyValue {
			path = table
		}
		keys := expression.Key()
		for keys.Next() {
			key := keys.Node()
			line = 1 + bytes.Count(data[:key.Raw.Offset], []byte("\n"))
			path = join(path, string(key.Data))
			if _, found := lines[path]; !found {
				lines[path] = line
			}
		}
		switch expression.Kind {
		case unstable.Table:
			table = path
			lines[path] = line
		case unstable.ArrayTable:
			tables[path]++
			table = numbered(path, tables[path])
			lines[table] = line
		}
	}
	return lines
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func numbered(path string, position int) string {
	return fmt.Sprintf("%s[%d]", path, position)
}

func (r *reader) reject(path, format string, args ...any) {
	line := 0
	for at := path; line == 0 && at != ""; at = at[:max(0, strings.LastIndexAny(at, ".["))] {
		line = r.lines[at]
	}
	r.problems = append(r.problems, problem{line, path, fmt.Sprintf(format, args...)})
}

func (r *reader) sorted() []string {
	position := func(p problem) int {
		if p.line == 0 {
			return math.MaxInt
		}
		return p.line
	}
	slices.SortStableFunc(r.problems, func(a, b problem) int {
		return cmp.Compare(position(a), position(b))
	})
	var texts []string
	for _, p := range r.problems {
		text := p.path + " " + p.text
		if p.line > 0 {
			text = fmt.Sprintf("line %d: %s", p.line, text)
		}
		texts = append(texts, text)
	}
	return texts
}

func newSection(r *reader, name string, values map[string]any) *section {
	return &section{reader: r, name: name, values: values, known: map[string]bool{}}
}

func (s *section) path(key string) string {
	return join(s.name, key)
}

func (s *section) take(key string) (any, bool) {
	s.known[key] = true
	value, found := s.values[key]
	return value, found
}

func (s *section) child(key string) (*section, bool) {
	value, found := s.take(key)
	values, isTable := value.(map[string]any)
	if found && !isTable {
		s.reject(s.path(key), "must be a section, written as [%s]", s.path(key))
	}
	return newSection(s.reader, s.path(key), values), isTable
}

func (s *section) finish() {
	for key := range s.values {
		if !s.known[key] {
			s.reject(s.path(key), "is not a known setting")
		}
	}
}

func (s *section) text(key string) (string, bool) {
	value, found := s.take(key)
	if !found {
		return "", false
	}
	text, isText := value.(string)
	if !isText {
		s.reject(s.path(key), "must be text in quotes")
		return "", false
	}
	return s.expand(key, text)
}

func (s *section) expand(key, text string) (string, bool) {
	complete := true
	expanded := variable.ReplaceAllStringFunc(text, func(match string) string {
		value := os.Getenv(match[2 : len(match)-1])
		if value == "" {
			s.reject(s.path(key), "uses %s, but that variable is missing or empty", match)
			complete = false
		}
		return value
	})
	return expanded, complete
}

func optional[T any](s *section, key string, fallback T, convert func(string) (T, error)) T {
	text, ok := s.text(key)
	if !ok {
		return fallback
	}
	value, err := convert(text)
	if err != nil {
		s.reject(s.path(key), "%s", err)
		return fallback
	}
	return value
}

func required[T any](s *section, key string, convert func(string) (T, error)) T {
	var empty T
	if _, found := s.values[key]; !found {
		s.known[key] = true
		s.reject(s.path(key), "is missing")
		return empty
	}
	return optional(s, key, empty, convert)
}

func (s *section) flag(key string, fallback bool) bool {
	value, found := s.take(key)
	if !found {
		return fallback
	}
	flag, isFlag := value.(bool)
	if !isFlag {
		s.reject(s.path(key), "must be true or false, without quotes")
		return fallback
	}
	return flag
}

func (s *section) number(key string, fallback, low, high int) int {
	value, found := s.take(key)
	if !found {
		return fallback
	}
	number, isNumber := value.(int64)
	if !isNumber || number < int64(low) || number > int64(high) {
		s.reject(s.path(key), "must be a whole number from %d to %d, without quotes", low, high)
		return fallback
	}
	return int(number)
}

func (s *section) secret(key string, check func(string) error) Secret {
	fileKey := key + "_file"
	_, typed := s.take(key)
	_, filed := s.take(fileKey)
	switch {
	case typed && filed:
		s.reject(s.path(key), "and %s are both set; keep one", s.path(fileKey))
	case typed:
		return s.secretFromVariable(key, check)
	case filed:
		return s.secretFromFile(fileKey, check)
	default:
		s.reject(s.path(key), "is missing; set %s, or use a variable", s.path(fileKey))
	}
	return Secret{}
}

func (s *section) secretFromVariable(key string, check func(string) error) Secret {
	if text, isText := s.values[key].(string); isText && !variable.MatchString(text) {
		s.reject(s.path(key), "is a secret, so it can't be typed here; use a file or a ${NAME} variable")
		return Secret{}
	}
	return optional(s, key, Secret{}, func(text string) (Secret, error) {
		return Secret{text}, check(text)
	})
}

func (s *section) secretFromFile(key string, check func(string) error) Secret {
	return optional(s, key, Secret{}, func(path string) (Secret, error) {
		data, err := readFile(path)
		if err != nil {
			return Secret{}, err
		}
		text := strings.TrimRight(string(data), "\r\n")
		if text == "" {
			return Secret{}, errors.New("points to an empty file")
		}
		return Secret{text}, check(text)
	})
}

func readFile(path string) ([]byte, error) {
	if _, err := absolute(path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, unusable("can't be read", err)
	}
	return data, nil
}

func absolute(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("must be a full path, starting with /")
	}
	return path, nil
}

func unusable(outcome string, err error) error {
	var failure *fs.PathError
	if errors.As(err, &failure) {
		err = failure.Err
	}
	return fmt.Errorf("%s: %w", outcome, err)
}
