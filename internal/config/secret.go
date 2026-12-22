package config

import (
	"fmt"
	"io"
)

type Secret struct {
	value string
}

func (s Secret) Reveal() string {
	return s.value
}

func (Secret) Format(state fmt.State, _ rune) {
	io.WriteString(state, "[secret]")
}
