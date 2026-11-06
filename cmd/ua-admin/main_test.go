package main

import (
	"strings"
	"testing"
)

func TestUAOperatorCLIClosedCommandsAndCanonicalInputs(t *testing.T) {
	valid := []string{"erase-subject", "--request-id=6e201904-7599-4b1c-a9a1-000000000001", "--policy=p1", "--generation=1", "--subject-id=9007199254740993"}
	parsed, e := parseOperatorCommand(valid)
	if e != nil || parsed.subject != 9007199254740993 {
		t.Fatal(parsed, e)
	}
	for _, args := range [][]string{append(append([]string{}, valid...), "--test-profile"), append(append([]string{}, valid...), "--generation=2"), append(append([]string{}, valid...), "--now=2026-11-05"), {"enable"}, {"ledger-create", "--force"}, {"erase-subject", "--subject-id=01"}, append(append([]string{}, valid...), strings.Repeat("x", 16385))} {
		if _, e := parseOperatorCommand(args); e == nil {
			t.Fatal("untrusted CLI shape", args[0])
		}
	}
	for _, value := range []string{"", strings.Repeat("g", 64), strings.Repeat("A", 64), strings.Repeat("0", 63)} {
		if operatorDigest(value) {
			t.Fatal("invalid digest")
		}
	}
}
