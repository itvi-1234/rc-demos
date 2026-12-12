package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type binding struct {
	Method, Path, BaseURL, TokenEnv string
}

const operation = "/todos/{id}"

func supportedCondition() map[string]any {
	return map[string]any{
		"kind": "api",
		"interface": map[string]any{
			"type": "http",
			"spec": map[string]any{
				"format": "openapi", "uri": "catalog://api/default/authenticated-todos", "version": "1.0.0",
			},
			"operations": []any{map[string]any{"method": "GET", "path": operation}},
		},
		"configuration": map[string]any{
			"env": []any{
				map[string]any{"name": "TODOS_API_URL", "property": "baseUrl", "required": true},
				map[string]any{"name": "TODOS_API_TOKEN", "property": "token", "required": true, "sensitive": true},
			},
		},
	}
}

func evaluate(profile []byte) error {
	var demand struct {
		Extensions []string
		Conditions []map[string]any
	}
	if err := yaml.Unmarshal(profile, &demand); err != nil {
		return errors.New("invalid demand: cannot decode Profile")
	}

	var unsupported []string
	for index, condition := range demand.Conditions {
		if !reflect.DeepEqual(condition, supportedCondition()) {
			unsupported = append(unsupported, fmt.Sprintf("condition %d does not match the supported Todos API demand", index+1))
		}
	}
	if len(demand.Conditions) != 1 {
		unsupported = append(unsupported, "expected exactly one condition")
	}
	extensions := map[string]bool{
		"https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2": true,
		"https://runtimeconditions.io/extensions/rc/env-configuration:v1alpha2":   true,
	}
	for _, extension := range demand.Extensions {
		if !extensions[extension] {
			unsupported = append(unsupported, "unrecognized or duplicate extension")
		}
		delete(extensions, extension)
	}
	if len(extensions) != 0 {
		unsupported = append(unsupported, "required extensions missing")
	}
	if len(unsupported) > 0 {
		return fmt.Errorf("unsupported demand: %s", strings.Join(unsupported, "; "))
	}
	return nil
}

func bind(contract []byte) (binding, error) {
	type securityScheme struct {
		Type, Scheme string
	}
	type valueSchema struct {
		Type     string
		Nullable bool
	}
	type response struct {
		Description string
		Content     map[string]struct {
			Schema struct {
				Type       string
				Nullable   bool
				Required   []string
				Properties map[string]valueSchema
			}
		}
	}
	var api struct {
		OpenAPI string
		Info    struct{ Version string }
		Paths   map[string]map[string]struct {
			Security   []map[string][]string
			Parameters []struct {
				Name, In string
				Required bool
				Schema   valueSchema
			}
			Responses map[string]response
		}
		Components struct {
			SecuritySchemes map[string]securityScheme `yaml:"securitySchemes"`
		}
	}
	if err := yaml.Unmarshal(contract, &api); err != nil {
		return binding{}, errors.New("fulfillment failure: cannot decode platform API contract")
	}
	get, exists := api.Paths[operation]["get"]
	if api.OpenAPI != "3.0.3" || api.Info.Version != "1.0.0" || !exists ||
		!reflect.DeepEqual(get.Security, []map[string][]string{{"todosToken": {}}}) ||
		api.Components.SecuritySchemes["todosToken"] != (securityScheme{"http", "bearer"}) ||
		get.Responses["200"].Description == "" || get.Responses["401"].Description == "" {
		return binding{}, errors.New("unsupported demand: platform API contract does not offer the requested bearer-authenticated operation")
	}
	if len(get.Parameters) != 1 {
		return binding{}, errors.New("unsupported demand: Todos API must declare a required integer id path parameter")
	}
	id := get.Parameters[0]
	if id.Name != "id" || id.In != "path" || !id.Required || id.Schema != (valueSchema{Type: "integer"}) {
		return binding{}, errors.New("unsupported demand: Todos API must declare a required integer id path parameter")
	}
	todo := get.Responses["200"].Content["application/json"].Schema
	if todo.Type != "object" || todo.Nullable {
		return binding{}, errors.New("unsupported demand: Todos API must return a JSON Todo object")
	}
	for _, field := range []struct{ name, kind string }{
		{"id", "integer"}, {"title", "string"}, {"completed", "boolean"},
	} {
		if !slices.Contains(todo.Required, field.name) || todo.Properties[field.name] != (valueSchema{Type: field.kind}) {
			return binding{}, fmt.Errorf("unsupported demand: Todos API response must require %s as %s", field.name, field.kind)
		}
	}
	return binding{Method: "GET", Path: operation, BaseURL: "TODOS_API_URL", TokenEnv: "TODOS_API_TOKEN"}, nil
}

func run(rc, profilePath, contractPath string) error {
	profile, err := os.ReadFile(profilePath)
	if err != nil {
		return errors.New("fulfillment failure: cannot read Profile")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	validate := exec.CommandContext(ctx, rc, "profile", "validate", "-")
	validate.Stdin = bytes.NewReader(profile)
	output, err := validate.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return errors.New("fulfillment failure: Profile validation timed out")
		}
		var exited *exec.ExitError
		diagnostic := strings.TrimSpace(string(output))
		if !errors.As(err, &exited) || strings.Contains(diagnostic, "cannot get the definition of extension") {
			return fmt.Errorf("fulfillment failure: validator or extension registry unavailable (%s)", diagnostic)
		}
		return fmt.Errorf("invalid demand: %s", diagnostic)
	}
	if err := evaluate(profile); err != nil {
		return err
	}
	contract, err := os.ReadFile(contractPath)
	if err != nil {
		return errors.New("fulfillment failure: cannot read platform API contract")
	}
	resolved, err := bind(contract)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(resolved)
}

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: consumer RC PROFILE OPENAPI")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
