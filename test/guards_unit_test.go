package live

import (
	"strings"
	"testing"
)

// wantError fails unless err is set and mentions every given fragment.
func wantError(t *testing.T, err error, fragments ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("accepted, want an error mentioning %q", fragments)
	}
	for _, f := range fragments {
		if !strings.Contains(err.Error(), f) {
			t.Errorf("error %q does not mention %q", err, f)
		}
	}
}

func TestParseUserID(t *testing.T) {
	for name, v := range map[string]string{
		"unset or empty": "",
		"blank":          " ",
		"zero":           "0",
		"zeros":          "000",
		"not a number":   "abc",
		"negative":       "-1",
		"too large":      "4294967296",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseUserID(v)
			wantError(t, err, "USERID")
		})
	}
	for v, want := range map[string]uint64{"1": 1, "4294967295": 4294967295} {
		if got, err := parseUserID(v); err != nil || got != want {
			t.Errorf("parseUserID(%q) = %d, %v, want %d", v, got, err, want)
		}
	}
}

func TestParseParkNo(t *testing.T) {
	for name, v := range map[string]string{
		"unset or empty": "",
		"blank":          " ",
		"zero":           "0",
		"not a number":   "abc",
		"negative":       "-1",
		"too large":      "18446744073709551616",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseParkNo(v)
			wantError(t, err, "PARKNO")
		})
	}
	if got, err := parseParkNo("5678"); err != nil || got != 5678 {
		t.Errorf("parseParkNo(5678) = %d, %v", got, err)
	}
}
