// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

// Package main provides the CLI entry point for the libvirt-kubernetes validator operator.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/api/v1alpha1"
	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/internal/controllers"
	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/internal/logging"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(v1alpha1.AddToScheme(scheme))
	metav1.AddToGroupVersion(scheme, v1alpha1.GroupVersion)
}

func main() {
	var (
		logLevel               string
		heartbeatCheckInterval time.Duration
		heartbeatGrace         time.Duration
		transitionGrace        time.Duration
		leaderElect            bool
	)
	flag.StringVar(&logLevel, "log-level", "info", "Log verbosity: debug, info, warn, or error")
	flag.DurationVar(&heartbeatCheckInterval, "heartbeat-check-interval", 10*time.Second, "How often to scan for silent heartbeats")
	flag.DurationVar(&heartbeatGrace, "heartbeat-grace", 5*time.Second, "Grace period added to each heartbeat TTL before declaring it stale")
	flag.DurationVar(&transitionGrace, "transition-grace", 3*time.Second, "Window after an XML hash change during which a hash mismatch is tolerated")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Enable leader election for HA deployments")
	flag.Parse()

	logging.Setup(os.Stderr, logLevel)

	ctrl.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))

	slog.Info("libvirt-kubernetes-validator starting")

	restCfg, err := ctrl.GetConfig()
	if err != nil {
		slog.Error("get rest config", "err", err)
		os.Exit(1)
	}

	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress: "0",
		},
		LeaderElection:   leaderElect,
		LeaderElectionID: "libvirt-kubernetes-validator",
	})
	if err != nil {
		slog.Error("create manager", "err", err)
		os.Exit(1)
	}

	if err := (&controllers.ValidatorController{
		Client:                 mgr.GetClient(),
		HeartbeatCheckInterval: heartbeatCheckInterval,
		HeartbeatGrace:         heartbeatGrace,
		TransitionGrace:        transitionGrace,
	}).SetupWithManager(mgr); err != nil {
		slog.Error("setup validator controller", "err", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		sig := <-sigCh
		slog.Info("received signal, shutting down", "signal", sig)
		cancel()
	}()

	if err := mgr.Start(ctx); err != nil && ctx.Err() == nil {
		slog.Error("manager error", "err", err)
		os.Exit(1)
	}

	slog.Info("libvirt-kubernetes-validator stopped")
}
