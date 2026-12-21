// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	_ "github.com/lib/pq"

	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	"github.com/mattermost/mattermost-operator/pkg/plugin/provisioner"
)

func main() {
	cfg, err := provisioner.ConfigFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "plugin-v2-provisioner config error: %v\n", err)
		os.Exit(2)
	}

	db, err := sql.Open("postgres", cfg.CoreDBDSN)
	if err != nil {
		fmt.Fprintf(os.Stderr, "plugin-v2-provisioner open postgres: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = db.Close() }()

	var secrets provisioner.SecretWriter
	if cfg.Action != pluginres.ProvisionerActionDisable {
		secrets, err = provisioner.NewInClusterSecretWriter()
		if err != nil {
			fmt.Fprintf(os.Stderr, "plugin-v2-provisioner init k8s client: %v\n", err)
			os.Exit(1)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	gk := provisioner.NewPostgresGatekeeper(db)
	if err := provisioner.Run(ctx, cfg, gk, secrets); err != nil {
		fmt.Fprintf(os.Stderr, "plugin-v2-provisioner %s failed: %v\n", cfg.Action, err)
		os.Exit(1)
	}
}
