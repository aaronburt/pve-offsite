package setup

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

var errStopped = errors.New("setup stopped early, so nothing was saved")

type Terminal struct {
	In         io.Reader
	Out        io.Writer
	ReadHidden func() (string, error)
}

type question struct {
	prompt   string
	fallback string
	optional bool
	hidden   bool
	check    func(string) error
}

func (t Terminal) say(format string, args ...any) {
	fmt.Fprintf(t.Out, format+"\n", args...)
}

func (t Terminal) ask(q question) (string, error) {
	for {
		fmt.Fprint(t.Out, q.prompt)
		if q.fallback != "" {
			fmt.Fprintf(t.Out, " [%s]", q.fallback)
		}
		fmt.Fprint(t.Out, ": ")
		read := t.readLine
		if q.hidden {
			read = t.readHiddenLine
		}
		answer, err := read()
		if err != nil {
			return "", errStopped
		}
		answer = strings.TrimSpace(answer)
		if answer == "" {
			answer = q.fallback
		}
		if answer == "" && q.optional {
			return "", nil
		}
		if answer == "" {
			t.say("  This one needs an answer.")
			continue
		}
		if q.check == nil {
			return answer, nil
		}
		if err := q.check(answer); err != nil {
			t.say("  That %s.", err)
			continue
		}
		return answer, nil
	}
}

func (t Terminal) confirm(prompt string) (bool, error) {
	answer, err := t.ask(question{prompt: prompt + " (yes or no)", fallback: "no", check: oneOf("yes", "no")})
	return answer == "yes", err
}

func oneOf(choices ...string) func(string) error {
	return func(answer string) error {
		for _, choice := range choices {
			if answer == choice {
				return nil
			}
		}
		return fmt.Errorf("must be %s", strings.Join(choices, " or "))
	}
}

func (t Terminal) readHiddenLine() (string, error) {
	line, err := t.ReadHidden()
	fmt.Fprintln(t.Out)
	return line, err
}

func (t Terminal) readLine() (string, error) {
	var line []byte
	for character := make([]byte, 1); ; {
		if _, err := io.ReadFull(t.In, character); err != nil {
			return "", err
		}
		if character[0] == '\n' {
			return string(line), nil
		}
		line = append(line, character[0])
	}
}
