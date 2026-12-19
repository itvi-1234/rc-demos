//go:build !slim

// Package kube checks a schema and a resource with the code of the Kubernetes API server. It
// follows the steps that the API server takes when a CustomResourceDefinition is created, and when
// a resource of it is created: the structural schema, the OpenAPI checks, list types, embedded
// objects and the CEL rules in x-kubernetes-validations.
//
// With the build tag slim, the package has the same API but runs none of the API server code; see
// kube_slim.go and SkippedChecks.
package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apiextensions-apiserver/pkg/apihelpers"
	apiextensionsinternal "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	crdvalidation "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel/model"
	structuraldefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	structurallisttype "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	schemaobjectmeta "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/objectmeta"
	structuralpruning "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	apiservervalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/apiserver/pkg/cel/environment"
)

// slim is true in the build that runs no Kubernetes API server code.
const slim = false

// Validator checks resources of one API as the Kubernetes API server does when they are created.
type Validator struct {
	versions map[string]*versionValidator
}

type versionValidator struct {
	structural  *structuralschema.Structural
	schema      apiservervalidation.SchemaValidator
	cel         *cel.Validator
	transitions []TransitionRule
}

// New checks the schemas as the API server checks a CustomResourceDefinition, and returns a
// Validator for resources of the API. The error lists what the API server would reject.
func New(api API) (*Validator, error) {
	crd, err := definition(api)
	if err != nil {
		return nil, err
	}
	apiextensionsv1.SetObjectDefaults_CustomResourceDefinition(crd)
	internal := &apiextensionsinternal.CustomResourceDefinition{}
	if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(crd, internal, nil); err != nil {
		return nil, err
	}
	if errs := crdvalidation.ValidateCustomResourceDefinition(context.Background(), internal); len(errs) > 0 {
		return nil, fmt.Errorf("Kubernetes rejects the schema: %s", join(errs))
	}
	validator := &Validator{versions: map[string]*versionValidator{}}
	for _, version := range api.Versions {
		v1, err := apihelpers.GetSchemaForVersion(crd, version.Name)
		if err != nil || v1 == nil {
			return nil, fmt.Errorf("version %s has no schema", version.Name)
		}
		validation := &apiextensionsinternal.CustomResourceValidation{}
		if err := apiextensionsv1.Convert_v1_CustomResourceValidation_To_apiextensions_CustomResourceValidation(v1, validation, nil); err != nil {
			return nil, err
		}
		structural, err := structuralschema.NewStructural(validation.OpenAPIV3Schema)
		if err != nil {
			return nil, fmt.Errorf("version %s: %w", version.Name, err)
		}
		structural = structural.DeepCopy()
		if err := structuraldefaulting.PruneDefaults(structural); err != nil {
			return nil, fmt.Errorf("version %s: %w", version.Name, err)
		}
		schemaValidator, _, err := apiservervalidation.NewSchemaValidator(validation.OpenAPIV3Schema)
		if err != nil {
			return nil, fmt.Errorf("version %s: %w", version.Name, err)
		}
		checked := &versionValidator{
			structural: structural,
			schema:     schemaValidator,
			cel:        cel.NewValidator(structural, true, celconfig.PerCallLimit),
		}
		transitions(structural, "", true, &checked.transitions)
		validator.versions[version.Name] = checked
	}
	return validator, nil
}

// definition makes the CustomResourceDefinition that the API server would hold for the API. Only
// its schemas matter here, so the names are made from the kind.
func definition(api API) (*apiextensionsv1.CustomResourceDefinition, error) {
	plural := strings.ToLower(api.Kind)
	crd := &apiextensionsv1.CustomResourceDefinition{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition"},
		ObjectMeta: metav1.ObjectMeta{Name: plural + "." + api.Group},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: api.Group,
			Names: apiextensionsv1.CustomResourceDefinitionNames{
				Kind: api.Kind, ListKind: api.Kind + "List", Plural: plural, Singular: plural,
			},
			Scope: apiextensionsv1.ResourceScope(api.Scope),
		},
	}
	for i, version := range api.Versions {
		schema := &apiextensionsv1.JSONSchemaProps{}
		if err := json.Unmarshal(version.Schema, schema); err != nil {
			return nil, fmt.Errorf("version %s: openAPIV3Schema: %w", version.Name, err)
		}
		crd.Spec.Versions = append(crd.Spec.Versions, apiextensionsv1.CustomResourceDefinitionVersion{
			Name: version.Name, Served: true, Storage: i == 0,
			Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: schema},
		})
	}
	return crd, nil
}

// transitions finds the CEL rules that use oldSelf. A rule with optionalOldSelf: true is also
// checked when a resource is created, so it is not listed.
func transitions(s *structuralschema.Structural, path string, root bool, found *[]TransitionRule) {
	if s == nil {
		return
	}
	if len(s.XValidations) > 0 {
		declType := model.SchemaDeclType(s, root || s.XEmbeddedResource)
		results, err := cel.Compile(s, declType, celconfig.PerCallLimit, environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion()), cel.StoredExpressionsEnvLoader())
		if err == nil {
			for i, result := range results {
				rule := s.XValidations[i]
				if result.UsesOldSelf && (rule.OptionalOldSelf == nil || !*rule.OptionalOldSelf) {
					where := path
					if where == "" {
						where = "(root)"
					}
					*found = append(*found, TransitionRule{Path: where, Rule: rule.Rule, Message: rule.Message})
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
		property := s.Properties[name]
		next := name
		if path != "" {
			next = path + "." + name
		}
		transitions(&property, next, false, found)
	}
	transitions(s.Items, path+"[*]", false, found)
	if s.AdditionalProperties != nil {
		transitions(s.AdditionalProperties.Structural, path+"[*]", false, found)
	}
}

// Has reports whether the Validator knows a version.
func (v *Validator) Has(version string) bool {
	return v.versions[version] != nil
}

// TransitionRules returns the rules of a version that use oldSelf. Validate does not check them,
// as the API server does not check them when a resource is created.
func (v *Validator) TransitionRules(version string) []TransitionRule {
	if checked := v.versions[version]; checked != nil {
		return checked.transitions
	}
	return nil
}

// UncheckedRules returns the CEL rules of a version that this build does not check. This build
// runs the CEL rules, so there are none.
func (v *Validator) UncheckedRules(version string) []TransitionRule {
	return nil
}

// UncheckedFormats returns the formats of a version that this build does not check. This build
// checks every format, so there are none.
func (v *Validator) UncheckedFormats(version string) []FormatAt {
	return nil
}

// Validate checks a resource, given as JSON, as the API server checks it when the resource is
// created. It works on a copy: it fills in defaults before the checks, as the API server does,
// but the caller's resource does not change. Each problem is one message, as Kubernetes writes it.
func (v *Validator) Validate(version string, resource []byte) ([]string, error) {
	checked := v.versions[version]
	if checked == nil {
		return nil, fmt.Errorf("no schema for version %s", version)
	}
	// Read numbers as Kubernetes does: whole numbers become int64, not float64.
	object := map[string]any{}
	if err := utiljson.Unmarshal(resource, &object); err != nil {
		return nil, err
	}
	// Find unknown fields as the API server does when it reads a resource with strict field
	// validation, which kubectl uses: in the metadata, in the rest of the resource, and in the
	// metadata of each embedded object.
	meta, foundMeta, unknown, err := schemaobjectmeta.GetObjectMetaWithOptions(object, schemaobjectmeta.ObjectMetaOptions{ReturnUnknownFieldPaths: true})
	if err != nil {
		return []string{fmt.Sprintf("metadata: %v", err)}, nil
	}
	unknown = append(unknown, structuralpruning.PruneWithOptions(object, checked.structural, true, structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true})...)
	structuraldefaulting.PruneNonNullableNullsWithoutDefaults(object, checked.structural)
	coerceErr, embedded := schemaobjectmeta.CoerceWithOptions(nil, object, checked.structural, false, schemaobjectmeta.CoerceOptions{ReturnUnknownFieldPaths: true})
	if coerceErr != nil {
		return []string{coerceErr.Error()}, nil
	}
	unknown = append(unknown, embedded...)
	if foundMeta {
		if err := schemaobjectmeta.SetObjectMeta(object, meta); err != nil {
			return nil, err
		}
	}
	var problems []string
	for _, path := range unknown {
		problems = append(problems, fmt.Sprintf("unknown field %q", path))
	}
	structuraldefaulting.Default(object, checked.structural)

	ctx := context.Background()
	var errs field.ErrorList
	errs = append(errs, apiservervalidation.ValidateCustomResource(nil, object, checked.schema)...)
	errs = append(errs, schemaobjectmeta.Validate(ctx, nil, object, checked.structural, false)...)
	errs = append(errs, structurallisttype.ValidateListSetsAndMaps(nil, checked.structural, object)...)
	// The API server checks the CEL rules only when nothing more basic is wrong. A schema without
	// CEL rules has no CEL validator, so then it adds no message about them.
	if checked.cel != nil {
		if blocking(errs) {
			errs = append(errs, field.Invalid(nil, nil, "some validation rules were not checked because the object was invalid; correct the existing errors to complete validation"))
		} else {
			celErrs, _ := checked.cel.Validate(ctx, nil, checked.structural, object, nil, celconfig.RuntimeCELCostBudget)
			errs = append(errs, celErrs...)
		}
	}
	for _, err := range errs {
		problems = append(problems, err.Error())
	}
	return problems, nil
}

func blocking(errs field.ErrorList) bool {
	for _, err := range errs {
		switch err.Type {
		case field.ErrorTypeNotSupported, field.ErrorTypeRequired, field.ErrorTypeTooLong, field.ErrorTypeTooMany, field.ErrorTypeTypeInvalid:
			return true
		}
	}
	return false
}

func join(errs field.ErrorList) string {
	var parts []string
	for _, err := range errs {
		parts = append(parts, err.Error())
	}
	return strings.Join(parts, "; ")
}
