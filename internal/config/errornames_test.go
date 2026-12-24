package config

import (
	"strings"
	"testing"
)

// A rejected configuration is logged: its message names an account without its e-mail address.
func TestAConfigErrorDoesNotHoldAnEMailAddress(t *testing.T) {
	const file = "claude-0a-first@example.com.json"
	for _, accounts := range []string{
		"[{auth_file: " + file + "}, {auth_file: " + file + "}]",
		"[{auth_file: " + file + ", reserve: maybe}]",
		"[{auth_file: " + file + ", reserve: custom}]",
		"[{auth_file: " + file + ", reserve_steps: [{cap: 1, hours: 1}]}]",
		"[{auth_file: " + file + ", session_steps: [{cap: 1, hours: 9}]}]",
		"[{auth_file: " + file + ", label: x}, {auth_file: claude-0b-second@example.com.json, label: x}]",
	} {
		_, err := Parse([]byte("accounts: " + accounts + "\nbuckets: {main: [m]}\n"))
		if err == nil || strings.Contains(err.Error(), "@example.com") {
			t.Errorf("%s: %v", accounts, err)
		}
	}
}
