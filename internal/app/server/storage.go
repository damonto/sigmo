package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/damonto/sigmo/internal/app/feature"
	"github.com/damonto/sigmo/internal/pkg/license"
	"github.com/damonto/sigmo/internal/pkg/settings"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

func openRuntime(ctx context.Context, resolvedDBPath string, cleanups *cleanupStack) (*Runtime, error) {
	db, err := storage.Open(ctx, resolvedDBPath)
	if err != nil {
		return nil, fmt.Errorf("configure storage: %w", err)
	}
	cleanups.Add(func(context.Context) error {
		if err := db.Close(); err != nil {
			return fmt.Errorf("close storage: %w", err)
		}
		return nil
	})

	store, err := settings.NewStore(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("load settings: %w", err)
	}

	authorization, err := license.New(ctx, license.Config{
		BaseURL: license.WorkerURL, LicensePublicKey: license.LicensePublicKey,
		IdentityPath: filepath.Join(filepath.Dir(resolvedDBPath), "device.identity"), Storage: db,
	})
	if err != nil {
		return nil, fmt.Errorf("configure authorization: %w", err)
	}
	return &Runtime{Store: store, Storage: db, License: authorization, Policy: feature.NewPolicy(authorization.Authorized)}, nil
}

func resolveDBPath(path string) (string, error) {
	if path != "" {
		if filepath.IsAbs(path) {
			return path, nil
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", fmt.Errorf("resolve db path: %w", err)
		}
		return abs, nil
	}
	dataDir, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dataDir, "sigmo", "sigmo.db"), nil
}

func dataDir() (string, error) {
	if value := os.Getenv("XDG_DATA_HOME"); value != "" {
		if !filepath.IsAbs(value) {
			return "", fmt.Errorf("XDG_DATA_HOME %q is relative", value)
		}
		return value, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home dir: %w", err)
	}
	if home == "" {
		return "", errors.New("user home dir is empty")
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("user home dir %q is relative", home)
	}
	return filepath.Join(home, ".local", "share"), nil
}
