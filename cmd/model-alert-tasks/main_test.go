package main

import "testing"

func TestOperatorArgumentsDefaultDryRun(t *testing.T) {
	v, e := parseModelTaskCommand([]string{"backfill-latest", "--source-cohort", "internal-v1"})
	if e != nil || v.Apply {
		t.Fatal(v, e)
	}
	for _, args := range [][]string{{"inspect", "--source-cohort", "v1", "--apply"}, {"backfill-latest", "--source-cohort", "v1", "--apply"}, {"reconcile", "--source-cohort", "v1", "--expected-run-id", "3", "--apply"}, {"inspect", "--source-cohort", "v1", "extra"}} {
		if _, e = parseModelTaskCommand(args); e == nil {
			t.Fatalf("invalid args accepted %v", args)
		}
	}
}
