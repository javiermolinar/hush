package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/javiermolinar/hush/app/internal/backendstart"
	"github.com/javiermolinar/hush/app/internal/headless"
	"github.com/javiermolinar/hush/tui"
	tuiv2 "github.com/javiermolinar/hush/tui/v2"
)

func localWorkspaceTrustAllowed(o headless.InteractiveOptions) bool {
	// Sharing links with a socket peer doesn't authorize a local grant.
	return o.Socket == "" && os.Getenv("HUSH_SOCKET") == "" && (o.Local == nil || *o.Local)
}

func reviewLocalWorkspaceTrust(ctx context.Context, bundle, cwd string) (path string, trusted, dismissed bool, decide func(context.Context, bool) error, err error) {
	out, err := runWorkspaceTrust(ctx, bundle, "review-work", "--cwd="+cwd)
	if err != nil {
		return "", false, false, nil, err
	}
	var review struct {
		Path, Expected     string
		Trusted, Dismissed bool
	}
	if err := json.Unmarshal(out, &review); err != nil || !filepath.IsAbs(review.Path) || len(review.Expected) != 64 {
		return "", false, false, nil, errors.New("invalid local workspace trust review")
	}
	return review.Path, review.Trusted, review.Dismissed, func(ctx context.Context, grant bool) error {
		action := "dismiss-reviewed-work"
		if grant {
			action = "grant-reviewed-work"
		}
		_, err := runWorkspaceTrust(ctx, bundle, action, "--cwd="+cwd, "--expect="+review.Expected)
		return err
	}, nil
}

func workspaceTrustOptions(o headless.InteractiveOptions) *tui.WorkspaceTrustOptions {
	if !localWorkspaceTrustAllowed(o) {
		return &tui.WorkspaceTrustOptions{}
	}
	return &tui.WorkspaceTrustOptions{Review: func(ctx context.Context, cwd string) (tui.WorkspaceTrustPreview, error) {
		path, trusted, dismissed, decide, err := reviewLocalWorkspaceTrust(ctx, o.Bundle, cwd)
		if err != nil {
			return tui.WorkspaceTrustPreview{}, err
		}
		return tui.WorkspaceTrustPreview{Path: path, Trusted: trusted, Dismissed: dismissed, Decide: decide}, nil
	}}
}

func workspaceTrustOptionsV2(o headless.InteractiveOptions) *tuiv2.WorkspaceTrustOptions {
	if !localWorkspaceTrustAllowed(o) {
		return &tuiv2.WorkspaceTrustOptions{}
	}
	return &tuiv2.WorkspaceTrustOptions{Review: func(ctx context.Context, cwd string) (tuiv2.WorkspaceTrustPreview, error) {
		path, trusted, dismissed, decide, err := reviewLocalWorkspaceTrust(ctx, o.Bundle, cwd)
		if err != nil {
			return tuiv2.WorkspaceTrustPreview{}, err
		}
		return tuiv2.WorkspaceTrustPreview{Path: path, Trusted: trusted, Dismissed: dismissed, Decide: decide}, nil
	}}
}

func runWorkspaceTrust(ctx context.Context, bundle string, args ...string) (out []byte, err error) {
	node, entry, cleanup, err := backendstart.LocalInvocation(ctx, bundle)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, cleanup()) }()
	cmd := exec.CommandContext(ctx, node, append([]string{entry, "trust"}, args...)...)
	cmd.Env = backendstart.RuntimeEnv()
	return cmd.Output()
}
