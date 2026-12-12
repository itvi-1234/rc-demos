package main

import (
	"runtimeconditions.io/x/rc/common"
	"runtimeconditions.io/x/rc/env"
)

func declaration() {
	_ = common.Api(
		common.Http{
			Spec: &common.Spec{
				Format:  common.FormatOpenapi,
				Uri:     "catalog://api/default/authenticated-todos",
				Version: &[]string{"1.0.0"}[0],
			},
			Operations: common.HttpOperations{
				{Method: common.MethodGet, Path: "/todos/{id}"},
			},
		},
		env.HttpConfiguration{Env: env.HttpConfigurationEnv{
			{Name: "TODOS_API_URL", Property: env.HttpConfigurationEnvPropertyBaseUrl, Required: &[]bool{true}[0]},
			{Name: "TODOS_API_TOKEN", Property: env.HttpConfigurationEnvPropertyToken, Required: &[]bool{true}[0], Sensitive: &[]bool{true}[0]},
		}},
	)
}
