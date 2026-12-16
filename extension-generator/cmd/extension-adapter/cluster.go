package main

import (
	"fmt"
	"os"

	"github.com/go-logr/logr"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/apply"
)

// connect is a variable so that tests can use a fake cluster.
var connect = connectKubeconfig

// connectKubeconfig reads the kubeconfig as kubectl does and returns the cluster and the
// namespace that the context names, or "" when it names none.
func connectKubeconfig(kubeconfig, contextName string) (apply.Cluster, string, error) {
	// client-go logs some errors, such as a cluster that cannot be reached, before it returns
	// them. The tool prints each error it gets, so the log lines would only repeat them.
	klog.SetLogger(logr.Discard())
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	config := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: contextName})
	raw, err := config.RawConfig()
	if err != nil {
		return apply.Cluster{}, "", fmt.Errorf("reading the kubeconfig: %w", err)
	}
	if contextName == "" {
		contextName = raw.CurrentContext
	}
	found, ok := raw.Contexts[contextName]
	if !ok {
		if contextName == "" {
			return apply.Cluster{}, "", fmt.Errorf("the kubeconfig has no current context; use --context")
		}
		return apply.Cluster{}, "", fmt.Errorf("the kubeconfig has no context %q", contextName)
	}
	restConfig, err := config.ClientConfig()
	if err != nil {
		return apply.Cluster{}, "", fmt.Errorf("reading the kubeconfig: %w", err)
	}
	// The API server can send warnings, such as for a deprecated API version. Print them as the
	// tool prints its own warnings, not as log lines.
	restConfig.WarningHandler = warningPrinter{}
	client, err := dynamic.NewForConfig(restConfig)
	if err != nil {
		return apply.Cluster{}, "", err
	}
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(restConfig)
	if err != nil {
		return apply.Cluster{}, "", err
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(discoveryClient))
	return apply.Cluster{Dynamic: client, Mapper: mapper}, found.Namespace, nil
}

// warningPrinter prints each warning of the API server as a warning: line on stderr.
type warningPrinter struct{}

var _ rest.WarningHandler = warningPrinter{}

func (warningPrinter) HandleWarningHeader(code int, agent string, text string) {
	if code == 299 && text != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", text)
	}
}
