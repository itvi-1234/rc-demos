package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSupportAndBinding(t *testing.T) {
	profile := read(t, "../profile.yaml")
	contract := read(t, "../todos.openapi.yaml")
	if err := evaluate(profile); err != nil {
		t.Fatal(err)
	}
	got, err := bind(contract)
	want := binding{"GET", "/todos/{id}", "TODOS_API_URL", "TODOS_API_TOKEN"}
	if err != nil || got != want {
		t.Fatalf("binding = %+v, %v", got, err)
	}

	for _, tc := range []struct{ name, old, replacement string }{
		{"operation", "method: GET", "method: POST"},
		{"contract", "version: 1.0.0", "version: 2.0.0"},
		{"configuration", "sensitive: true", "sensitive: false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := bytes.Replace(profile, []byte(tc.old), []byte(tc.replacement), 1)
			if err := evaluate(changed); err == nil || !strings.Contains(err.Error(), "condition 1") {
				t.Fatalf("expected unsupported condition, got %v", err)
			}
		})
	}
	for _, field := range []string{"version: 1.0.0", "  /todos/{id}:", "scheme: bearer", "'401':"} {
		changed := bytes.Replace(contract, []byte(field), []byte("unsupported:"), 1)
		if _, err := bind(changed); err == nil {
			t.Fatalf("accepted incompatible contract after editing %q", field)
		}
	}
}

func TestContractRejectsIncompatibleParameterAndResponse(t *testing.T) {
	contract := read(t, "../todos.openapi.yaml")
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"parameter name", "name: id", "name: todoId", "integer id path parameter"},
		{"parameter location", "in: path", "in: query", "integer id path parameter"},
		{"parameter optional", "required: true", "required: false", "integer id path parameter"},
		{"parameter type", "type: integer\n      security:", "type: string\n      security:", "integer id path parameter"},
		{"response media type", "application/json:", "text/plain:", "JSON Todo object"},
		{"response type", "type: object", "type: array", "JSON Todo object"},
		{"response id type", "id: {type: integer}", "id: {type: string}", "require id as integer"},
		{"response title optional", "required: [id, title, completed]", "required: [id, completed]", "require title as string"},
		{"response completed nullable", "completed: {type: boolean}", "completed: {type: boolean, nullable: true}", "require completed as boolean"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := bytes.Replace(contract, []byte(tc.old), []byte(tc.replacement), 1)
			if bytes.Equal(changed, contract) {
				t.Fatal("test did not alter the contract")
			}
			if _, err := bind(changed); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestEveryConditionIsEvaluated(t *testing.T) {
	profile := read(t, "../profile.yaml")
	_, condition, _ := bytes.Cut(profile, []byte("conditions:\n"))
	for _, before := range []bool{false, true} {
		unsupported := bytes.Replace(condition, []byte("method: GET"), []byte("method: POST"), 1)
		prefix := append(bytes.Clone(profile), unsupported...)
		want := "condition 2"
		if before {
			prefix = append(bytes.Replace(profile, condition, unsupported, 1), condition...)
			want = "condition 1"
		}
		err := evaluate(prefix)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "exactly one") {
			t.Fatalf("expected rejection for %s, got %v", want, err)
		}
	}
}

func TestIndependentValidation(t *testing.T) {
	rc := os.Getenv("RC_CLI")
	if rc == "" {
		t.Skip("set RC_CLI to run the published validator")
	}
	profile := read(t, "../profile.yaml")
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"invalid", "property: token", "property: unsupported", "invalid demand"},
		{"valid but unsupported", "method: GET", "method: POST", "unsupported demand"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "profile.yaml")
			changed := bytes.Replace(profile, []byte(tc.old), []byte(tc.replacement), 1)
			if err := os.WriteFile(path, changed, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(rc, path, "../todos.openapi.yaml"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, err)
			}
			if got := read(t, path); !bytes.Equal(got, changed) {
				t.Fatal("consumer changed the input Profile")
			}
		})
	}
}
