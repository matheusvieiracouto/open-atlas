package devdb_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stratum/pkg/devdb"
	"stratum/pkg/provider/registry"
)

func TestG5_CFG17_DockerDevURL(t *testing.T) {
	t.Run("parse_valid_docker_urls", func(t *testing.T) {
		cases := []struct {
			raw        string
			wantImage  string
			wantDB     string
			wantSearch string
		}{
			{"docker://postgres", "postgres:latest", "dev", ""},
			{"docker://postgres/17", "postgres:17", "dev", ""},
			{"docker://postgres/17/mydb", "postgres:17", "mydb", ""},
			{"docker://postgres/17-alpine/app_dev?search_path=public", "postgres:17-alpine", "app_dev", "public"},
			{"docker://postgres:16/custom", "postgres:16", "custom", ""},
			{"docker://postgresql/18/dev", "postgres:18", "dev", ""},
		}
		for _, tc := range cases {
			spec, err := devdb.ParseDockerDevURL(tc.raw)
			if err != nil {
				t.Fatalf("ParseDockerDevURL(%q) unexpected error: %v", tc.raw, err)
			}
			if spec.Image != tc.wantImage || spec.Database != tc.wantDB || spec.SearchPath != tc.wantSearch {
				t.Fatalf("ParseDockerDevURL(%q) = %+v, want image=%q db=%q search_path=%q",
					tc.raw, spec, tc.wantImage, tc.wantDB, tc.wantSearch)
			}
		}
	})

	t.Run("reject_invalid_and_injection_urls", func(t *testing.T) {
		bad := []string{
			"postgres://localhost/dev",
			"docker://mysql/8",
			"docker://postgres/17;rm -rf /",
			"docker://postgres/--privileged/dev",
			"docker://postgres/17/bad$db",
			"docker://" + "u" + ":" + "p" + "@postgres/17/dev",
			"docker://postgres/17/dev/extra",
		}
		for _, raw := range bad {
			if _, err := devdb.ParseDockerDevURL(raw); err == nil {
				t.Fatalf("expected error for invalid docker URL %q", raw)
			}
		}
	})

	t.Run("detect_docker_and_podman_runtimes", func(t *testing.T) {
		t.Setenv("STRATUM_CONTAINER_RUNTIME", "")
		// Docker preferred when both present.
		rt, err := devdb.DetectContainerRuntime(func(name string) (string, error) {
			if name == "docker" || name == "podman" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		})
		if err != nil || rt != "docker" {
			t.Fatalf("expected docker, got %q (err=%v)", rt, err)
		}

		// Falls back to podman when docker is absent.
		rt, err = devdb.DetectContainerRuntime(func(name string) (string, error) {
			if name == "podman" {
				return "/usr/bin/podman", nil
			}
			return "", errors.New("not found")
		})
		if err != nil || rt != "podman" {
			t.Fatalf("expected podman fallback, got %q (err=%v)", rt, err)
		}

		// Neither installed -> ErrContainerRuntimeUnavailable.
		_, err = devdb.DetectContainerRuntime(func(string) (string, error) {
			return "", errors.New("not found")
		})
		if !errors.Is(err, devdb.ErrContainerRuntimeUnavailable) {
			t.Fatalf("expected ErrContainerRuntimeUnavailable, got: %v", err)
		}

		// STRATUM_CONTAINER_RUNTIME=podman forces podman even when docker exists.
		t.Setenv("STRATUM_CONTAINER_RUNTIME", "podman")
		rt, err = devdb.DetectContainerRuntime(func(name string) (string, error) {
			return "/usr/bin/" + name, nil
		})
		if err != nil || rt != "podman" {
			t.Fatalf("expected podman via env override, got %q (err=%v)", rt, err)
		}
	})

	t.Run("start_poll_and_idempotent_cleanup_with_podman", func(t *testing.T) {
		var runCalled, portCalled, rmCalls atomic.Int32
		var readyAttempts atomic.Int32
		var usedRuntime string
		var runArgs []string

		runner := func(_ context.Context, runtime string, args ...string) ([]byte, error) {
			usedRuntime = runtime
			if len(args) == 0 {
				return nil, errors.New("empty args")
			}
			switch args[0] {
			case "run":
				runCalled.Add(1)
				runArgs = append([]string{}, args...)
				return []byte("ctr_abc123def456\n"), nil
			case "port":
				portCalled.Add(1)
				return []byte("127.0.0.1:49152\n"), nil
			case "rm":
				rmCalls.Add(1)
				return []byte("ctr_abc123def456\n"), nil
			default:
				return nil, fmt.Errorf("unexpected subcommand %q", args[0])
			}
		}

		ready := func(_ context.Context, dsn string) error {
			if readyAttempts.Add(1) < 2 {
				return errors.New("starting up")
			}
			if !strings.Contains(dsn, "@127.0.0.1:49152/app_dev") || !strings.Contains(dsn, "search_path=public") {
				return fmt.Errorf("unexpected DSN: %s", dsn)
			}
			return nil
		}

		dsn, cleanup, err := devdb.StartDockerDev(context.Background(), "docker://postgres/17/app_dev?search_path=public", devdb.DockerDevOptions{
			Runtime:      "podman",
			Runner:       runner,
			ReadyCheck:   ready,
			ReadyTimeout: 2 * time.Second,
			PollInterval: 5 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("StartDockerDev failed: %v", err)
		}
		if usedRuntime != "podman" {
			t.Fatalf("expected podman runtime, got %q", usedRuntime)
		}
		if runCalled.Load() != 1 || portCalled.Load() != 1 || readyAttempts.Load() != 2 {
			t.Fatalf("unexpected call counts run=%d port=%d ready=%d", runCalled.Load(), portCalled.Load(), readyAttempts.Load())
		}
		if runArgs[len(runArgs)-1] != "postgres:17" || runArgs[len(runArgs)-2] != "--" {
			t.Fatalf("expected '-- postgres:17' at end of runArgs, got %v", runArgs)
		}
		if !strings.HasPrefix(dsn, "postgres://postgres:") {
			t.Fatalf("unexpected DSN prefix: %s", dsn)
		}

		// Cleanup must be idempotent (calling twice only invokes rm once).
		cleanup()
		cleanup()
		if rmCalls.Load() != 1 {
			t.Fatalf("expected idempotent cleanup (1 rm call), got %d", rmCalls.Load())
		}
	})

	t.Run("cleanup_runs_on_readiness_timeout", func(t *testing.T) {
		var rmCalls atomic.Int32
		runner := func(_ context.Context, _ string, args ...string) ([]byte, error) {
			switch args[0] {
			case "run":
				return []byte("ctr_timeout_999\n"), nil
			case "port":
				return []byte("127.0.0.1:49999\n"), nil
			case "rm":
				rmCalls.Add(1)
				return nil, nil
			default:
				return nil, nil
			}
		}
		_, _, err := devdb.StartDockerDev(context.Background(), "docker://postgres/17", devdb.DockerDevOptions{
			Runtime:      "docker",
			Runner:       runner,
			ReadyCheck:   func(context.Context, string) error { return errors.New("not ready") },
			ReadyTimeout: 25 * time.Millisecond,
			PollInterval: 5 * time.Millisecond,
		})
		if err == nil {
			t.Fatal("expected timeout error from StartDockerDev")
		}
		if rmCalls.Load() != 1 {
			t.Fatalf("expected container cleanup on timeout, got %d rm calls", rmCalls.Load())
		}
	})

	t.Run("registry_detects_postgres_dialect_for_docker_url", func(t *testing.T) {
		d, err := registry.DetectDialect("file://schema.sql", "docker://postgres/17/dev")
		if err != nil {
			t.Fatalf("DetectDialect failed: %v", err)
		}
		if d != "postgres" {
			t.Fatalf("expected dialect postgres, got %q", d)
		}
		if registry.IsLiveDBScheme("docker://postgres/17/dev") {
			t.Fatal("expected IsLiveDBScheme(docker://...) == false")
		}
		if _, err := registry.DetectDialect("docker://mysql/8"); err == nil {
			t.Fatal("expected error for unsupported docker://mysql/8")
		}
	})
}

func TestG5_CFG17_CodeReviewEdgeCases(t *testing.T) {
	// Invalid explicit runtime is rejected.
	if _, _, err := devdb.StartDockerDev(context.Background(), "docker://postgres/17", devdb.DockerDevOptions{
		Runtime: "sh",
	}); !errors.Is(err, devdb.ErrContainerRuntimeUnavailable) {
		t.Fatalf("expected ErrContainerRuntimeUnavailable for invalid runtime 'sh', got: %v", err)
	}

	// Non-numeric warning output from docker port is rejected and triggers cleanup.
	var rmCalls atomic.Int32
	_, _, err := devdb.StartDockerDev(context.Background(), "docker://postgres/17", devdb.DockerDevOptions{
		Runtime: "docker",
		Runner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			switch args[0] {
			case "run":
				return []byte("ctr_badport\n"), nil
			case "port":
				return []byte("WARNING: something:notaport\n"), nil
			case "rm":
				rmCalls.Add(1)
				return nil, nil
			default:
				return nil, nil
			}
		},
		ReadyCheck: func(context.Context, string) error { return nil },
	})
	if err == nil || rmCalls.Load() != 1 {
		t.Fatalf("expected error and cleanup on invalid port output, err=%v rmCalls=%d", err, rmCalls.Load())
	}

	// Multi-line port output prefers 127.0.0.1 over IPv6.
	dsn, cleanup, err := devdb.StartDockerDev(context.Background(), "docker://postgres/17/dev", devdb.DockerDevOptions{
		Runtime: "docker",
		Runner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			switch args[0] {
			case "run":
				return []byte("ctr_dualstack\n"), nil
			case "port":
				return []byte("[::]:54321\n127.0.0.1:54322\n"), nil
			default:
				return nil, nil
			}
		},
		ReadyCheck: func(context.Context, string) error { return nil },
	})
	if err != nil {
		t.Fatalf("dualstack StartDockerDev failed: %v", err)
	}
	defer cleanup()
	if !strings.Contains(dsn, "@127.0.0.1:54322/dev") {
		t.Fatalf("expected IPv4 preference 127.0.0.1:54322, got DSN: %s", dsn)
	}

	// Orphan cleanup attempts rm -f <containerName> when run returns error.
	var orphanRM atomic.Int32
	_, _, err = devdb.StartDockerDev(context.Background(), "docker://postgres/17", devdb.DockerDevOptions{
		Runtime: "docker",
		Runner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if args[0] == "run" {
				return nil, context.Canceled
			}
			if args[0] == "rm" && len(args) >= 3 && strings.HasPrefix(args[2], "stratum-dev-") {
				orphanRM.Add(1)
				return nil, nil
			}
			return nil, nil
		},
	})
	if err == nil || orphanRM.Load() != 1 {
		t.Fatalf("expected orphan cleanup on canceled run, err=%v orphanRM=%d", err, orphanRM.Load())
	}
}
