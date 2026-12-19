// package main implements the provider-kserve provider.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	ctrl "sigs.k8s.io/controller-runtime"

	runtimepreflight "github.com/openeverest/openeverest/v2/provider-runtime/preflight"
	"github.com/openeverest/openeverest/v2/provider-runtime/reconciler"

	"github.com/openeverest/provider-kserve/internal/clusterpreflight"
	"github.com/openeverest/provider-kserve/internal/provider"
)

// main is the entry point for the provider.
func main() {
	var admission bool
	var preflightSpec string
	var preflightMatrix string
	var preflightOptions string
	flag.BoolVar(&admission, "admission", true, "Serve the Instance admission webhook, with the serving certificate the chart mounts.")
	flag.StringVar(&preflightSpec, "preflight-spec", "", "Run the provider upgrade preflight against the target Provider spec and exit.")
	flag.StringVar(&preflightMatrix, "preflight-matrix", "", "Compatibility matrix used by the cluster preflight.")
	flag.StringVar(&preflightOptions, "preflight-options", "", "Chart ownership options used by the cluster preflight.")
	flag.Parse()

	l := ctrl.Log.WithName("setup")
	ctx := ctrl.SetupSignalHandler()

	p := provider.New()

	if preflightSpec != "" || preflightMatrix != "" || preflightOptions != "" {
		if preflightSpec == "" || preflightMatrix == "" || preflightOptions == "" {
			fmt.Fprintln(os.Stderr, "preflight requires --preflight-spec, --preflight-matrix, and --preflight-options")
			os.Exit(1)
		}
		if err := runtimepreflight.Run(ctx, p, runtimepreflight.Options{TargetSpecFile: preflightSpec}); err != nil {
			if !errors.Is(err, runtimepreflight.ErrUpgradeBlocked) {
				fmt.Fprintln(os.Stderr, "provider upgrade preflight could not run:", err)
			}
			os.Exit(1)
		}
		if err := clusterpreflight.Run(ctx, preflightMatrix, preflightOptions); err != nil {
			if !errors.Is(err, clusterpreflight.ErrBlocked) {
				fmt.Fprintln(os.Stderr, "cluster preflight could not run:", err)
			}
			os.Exit(1)
		}
		return
	}

	opts := []reconciler.ReconcilerOption{
		// Serve the health and readiness probes.
		reconciler.WithServer(reconciler.ServerConfig{Port: 8082}),
	}
	if admission {
		opts = append(opts, reconciler.WithAdmission())
	}

	r, err := reconciler.New(ctx, p, opts...)
	if err != nil {
		l.Error(err, "unable to create reconciler")
		os.Exit(1)
	}
	p.SetClient(r.GetManager().GetClient())

	if err := provider.SetupGatewayAuth(r.GetManager()); err != nil {
		l.Error(err, "unable to set up AI Gateway auth controller")
		os.Exit(1)
	}

	if err := r.Start(ctx); err != nil {
		l.Error(err, "unable to start reconciler")
		os.Exit(1)
	}
}
