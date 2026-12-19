package playground

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

// TestGenerateLinks checks that every file of every extension has links, and that each link
// points inside its texts.
func TestGenerateLinks(t *testing.T) {
	for _, c := range inputCases {
		input := readInput(t, c.input)
		result, err := Generate([]Input{input}, GenerateOptions{IDPrefix: testPrefix, Version: c.version, Renames: c.renames})
		if err != nil {
			t.Fatalf("%s: %v", c.input, err)
		}
		inputLines := strings.Count(input.Data, "\n") + 1
		for _, extension := range result.Extensions {
			if len(extension.Links) != len(extension.Files) {
				t.Errorf("%s: links for %d files, want %d", c.input, len(extension.Links), len(extension.Files))
			}
			for path, data := range extension.Files {
				links, ok := extension.Links[path]
				if !ok || len(links) == 0 {
					t.Errorf("%s: %s has no links", c.input, path)
				}
				outputLines := strings.Count(data, "\n") + 1
				for _, link := range links {
					if link.From.Start < 1 || link.From.End > outputLines {
						t.Errorf("%s: %s: %+v is outside the file", c.input, path, link)
					}
					for _, target := range link.To {
						if target.Source != "input" || target.End > inputLines {
							t.Errorf("%s: %s: %+v is outside the input", c.input, path, link)
						}
					}
				}
			}
		}
	}
}

// TestAdaptLinksAndProblems checks the links of the resources of each starter Profile, and the
// problems of a Profile with a wrong value.
func TestAdaptLinksAndProblems(t *testing.T) {
	result, err := Generate([]Input{readInput(t, "../crossplane/manifests/platform/xrd-redis-cache.yaml")}, GenerateOptions{IDPrefix: testPrefix, Version: "0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	starter := result.Extensions[0].StarterProfile
	adapted, err := Adapt(starter, result.Files, AdaptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(adapted.Links) == 0 || adapted.Problems != nil {
		t.Errorf("got links %v and problems %v", adapted.Links, adapted.Problems)
	}
	for _, link := range adapted.Links {
		for _, target := range link.To {
			if target.Source == "adapter" {
				if _, ok := result.Files[target.Path]; !ok {
					t.Errorf("%+v names a file that generate did not return", target)
				}
			}
		}
	}

	broken := strings.Replace(starter, "type: v1alpha1", "type: v1alpha1\n      size: huge", 1)
	adapted, err = Adapt(broken, result.Files, AdaptOptions{})
	if err == nil || len(adapted.Problems) != 1 {
		t.Fatalf("got %v, %+v", err, adapted)
	}
	problem := adapted.Problems[0]
	huge := strings.Count(broken[:strings.Index(broken, "size: huge")], "\n") + 1
	if problem.Field != "interface.size" || len(problem.To) != 1 || problem.To[0].Range != (sourcemap.Range{Start: huge, End: huge}) {
		t.Errorf("got %+v, want line %d", problem, huge)
	}

	// An option problem has no problems.
	adapted, err = Adapt(starter, result.Files, AdaptOptions{Namespace: "Bad_Name"})
	if err == nil || !strings.Contains(err.Error(), "Namespace") || adapted.Problems != nil {
		t.Errorf("got %v, %+v", err, adapted)
	}
}

func TestComplexPromiseProfiles(t *testing.T) {
	promise, err := os.ReadFile(filepath.Join(moduleRoot, "testdata/inputs/complex-promise.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := Generate([]Input{{Name: "postgres-promise.yaml", Data: string(promise)}}, GenerateOptions{IDPrefix: testPrefix})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"good.yaml", "bad.yaml"} {
		profile, err := os.ReadFile(filepath.Join(moduleRoot, "testdata/complex-profiles", name))
		if err != nil {
			t.Fatal(err)
		}
		adapted, err := Adapt(string(profile), result.Files, AdaptOptions{})
		lines := strings.Split(string(profile), "\n")
		if err != nil {
			if len(adapted.Problems) == 0 {
				t.Errorf("%s: %v has no problems", name, err)
			}
			for _, problem := range adapted.Problems {
				if len(problem.To) == 0 || problem.To[0].End > len(lines) {
					t.Errorf("%s: %+v", name, problem)
				}
			}
			continue
		}
		if len(adapted.Links) == 0 {
			t.Errorf("%s: no links", name)
		}
		// Every value under spec points to the same key in the Profile.
		output := strings.Split(adapted.Resources, "\n")
		for _, link := range adapted.Links {
			text := strings.TrimSpace(output[link.From.Start-1])
			if link.From.End != link.From.Start || len(link.To) != 1 || link.To[0].Source != "profile" || !strings.Contains(text, ": ") {
				continue
			}
			key, _, _ := strings.Cut(strings.TrimPrefix(text, "- "), ": ")
			if strings.HasPrefix(key, "runtimeconditions.io/") {
				// An annotation points to the name it holds.
				continue
			}
			if !strings.Contains(lines[link.To[0].Start-1], key) {
				t.Errorf("%s: %q points to %q", name, text, lines[link.To[0].Start-1])
			}
		}
	}
}
