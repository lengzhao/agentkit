package acpremote

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestExcludeEnv(t *testing.T) {
	t.Setenv("PERSONAL_TEST", "private")
	env := commandEnv(map[string]string{"PERSONAL_TEST": "override", "KEEP_TEST": "ok"}, []string{"PERSONAL_TEST"})
	if slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "PERSONAL_TEST=") }) || !slices.Contains(env, "KEEP_TEST=ok") || os.Getenv("PERSONAL_TEST") != "private" {
		t.Fatal("invalid child environment")
	}
}
