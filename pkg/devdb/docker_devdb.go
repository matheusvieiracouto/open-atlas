package devdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrContainerRuntimeUnavailable is returned when neither docker nor podman is
// installed or reachable to start a docker:// dev database (CFG-17).
var ErrContainerRuntimeUnavailable = errors.New("stratum: nenhum runtime de container (docker ou podman) encontrado para --dev-url docker://")

// DockerDevSpec holds the validated components parsed from a docker:// dev URL.
type DockerDevSpec struct {
	Engine     string // "postgres"
	Image      string // e.g. "postgres:17"
	Tag        string // e.g. "17"
	Database   string // e.g. "dev"
	SearchPath string // optional search_path query parameter
}

// DockerCommandRunner executes container runtime commands (injectable for tests).
type DockerCommandRunner func(ctx context.Context, runtime string, args ...string) ([]byte, error)

// DockerReadyCheck checks whether the ephemeral PostgreSQL DSN is accepting connections.
type DockerReadyCheck func(ctx context.Context, dsn string) error

// DockerDevOptions configures ephemeral container startup (defaults are safe for production).
type DockerDevOptions struct {
	Runtime      string
	LookPath     func(file string) (string, error)
	Runner       DockerCommandRunner
	ReadyCheck   DockerReadyCheck
	ReadyTimeout time.Duration
	PollInterval time.Duration
}

var (
	reDockerTag        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	reDockerDBName     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,62}$`)
	reDockerSearchPath = regexp.MustCompile(`^[A-Za-z0-9_,".$ -]{1,128}$`)
)

// IsDockerDevURL reports whether raw uses the docker:// dev-database scheme.
func IsDockerDevURL(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "docker://")
}

// ParseDockerDevURL parses an Atlas-compatible docker:// dev URL such as:
//   - docker://postgres/17
//   - docker://postgres/17/dev?search_path=public
//   - docker://postgres:17-alpine/dev
//   - docker://postgres
func ParseDockerDevURL(raw string) (*DockerDevSpec, error) {
	s := strings.TrimSpace(raw)
	if !IsDockerDevURL(s) {
		return nil, fmt.Errorf("%w: esperado esquema docker://", ErrInvalidDevURL)
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("%w: docker:// URL inválida: %v", ErrInvalidDevURL, err)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: docker:// URL não aceita credenciais na autoridade", ErrInvalidDevURL)
	}

	host := strings.TrimSpace(u.Host)
	engine := strings.ToLower(host)
	tag := ""
	if colon := strings.IndexByte(host, ':'); colon >= 0 {
		engine = strings.ToLower(host[:colon])
		tag = strings.TrimSpace(host[colon+1:])
	}
	if engine != "postgres" && engine != "postgresql" {
		return nil, fmt.Errorf("%w: docker:// suporta apenas postgres (recebido %q)", ErrInvalidDevURL, engine)
	}

	pathParts := []string{}
	for _, seg := range strings.Split(strings.Trim(u.Path, "/"), "/") {
		if seg != "" {
			pathParts = append(pathParts, seg)
		}
	}

	dbName := "dev"
	if tag == "" {
		switch len(pathParts) {
		case 0:
			tag = "latest"
		case 1:
			tag = pathParts[0]
		case 2:
			tag = pathParts[0]
			dbName = pathParts[1]
		default:
			return nil, fmt.Errorf("%w: docker:// URL tem segmentos extras no caminho (%q)", ErrInvalidDevURL, u.Path)
		}
	} else {
		switch len(pathParts) {
		case 0:
			// keep default dbName
		case 1:
			dbName = pathParts[0]
		default:
			return nil, fmt.Errorf("%w: docker:// URL tem segmentos extras no caminho (%q)", ErrInvalidDevURL, u.Path)
		}
	}

	if !reDockerTag.MatchString(tag) {
		return nil, fmt.Errorf("%w: tag de imagem docker:// inválida %q", ErrInvalidDevURL, tag)
	}
	if !reDockerDBName.MatchString(dbName) {
		return nil, fmt.Errorf("%w: nome de banco docker:// inválido %q", ErrInvalidDevURL, dbName)
	}

	searchPath := strings.TrimSpace(u.Query().Get("search_path"))
	if searchPath != "" && !reDockerSearchPath.MatchString(searchPath) {
		return nil, fmt.Errorf("%w: search_path inválido em docker:// URL", ErrInvalidDevURL)
	}

	return &DockerDevSpec{
		Engine:     "postgres",
		Image:      "postgres:" + tag,
		Tag:        tag,
		Database:   dbName,
		SearchPath: searchPath,
	}, nil
}

// DetectContainerRuntime resolves docker or podman (honoring STRATUM_CONTAINER_RUNTIME
// if explicitly set to "docker" or "podman").
func DetectContainerRuntime(lookPath func(string) (string, error)) (string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if pref := strings.ToLower(strings.TrimSpace(os.Getenv("STRATUM_CONTAINER_RUNTIME"))); pref != "" {
		if pref != "docker" && pref != "podman" {
			return "", fmt.Errorf("%w: STRATUM_CONTAINER_RUNTIME inválido %q (use docker ou podman)", ErrContainerRuntimeUnavailable, pref)
		}
		if _, err := lookPath(pref); err != nil {
			return "", fmt.Errorf("%w: runtime %q não encontrado no PATH", ErrContainerRuntimeUnavailable, pref)
		}
		return pref, nil
	}
	for _, candidate := range []string{"docker", "podman"} {
		if _, err := lookPath(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", ErrContainerRuntimeUnavailable
}

func redactDockerArgs(args []string) []string {
	safe := make([]string, len(args))
	for i, a := range args {
		upper := strings.ToUpper(a)
		if strings.HasPrefix(upper, "POSTGRES_PASSWORD=") || strings.Contains(upper, "PASSWORD=") || strings.Contains(upper, "SECRET=") || strings.Contains(upper, "TOKEN=") {
			if eq := strings.IndexByte(a, '='); eq >= 0 {
				safe[i] = a[:eq+1] + "[REDACTED]"
				continue
			}
		}
		safe[i] = a
	}
	return safe
}

func runDockerWithEnv(ctx context.Context, runtime string, extraEnv []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, runtime, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w (output: %s)", runtime, strings.Join(redactDockerArgs(args), " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func defaultDockerRunner(ctx context.Context, runtime string, args ...string) ([]byte, error) {
	return runDockerWithEnv(ctx, runtime, nil, args...)
}

func defaultPGReadyCheck(ctx context.Context, dsn string) error {
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := pgx.Connect(pctx, dsn)
	if err != nil {
		return err
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer ccancel()
		_ = conn.Close(cctx)
	}()
	var one int
	return conn.QueryRow(pctx, "SELECT 1").Scan(&one)
}

func parseMappedHostPort(raw string) (host string, port string, err error) {
	var fallbackHost, fallbackPort string
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.LastIndexByte(line, ':')
		if idx <= 0 || idx+1 >= len(line) {
			continue
		}
		h := strings.TrimSpace(line[:idx])
		p := strings.TrimSpace(line[idx+1:])
		pNum, convErr := strconv.Atoi(p)
		if convErr != nil || pNum < 1 || pNum > 65535 {
			continue
		}
		if h == "0.0.0.0" || h == "127.0.0.1" {
			return "127.0.0.1", p, nil
		}
		if fallbackPort == "" {
			if h == "[::]" || h == "::" {
				fallbackHost = "[::1]"
			} else {
				fallbackHost = h
			}
			fallbackPort = p
		}
	}
	if fallbackPort != "" {
		return fallbackHost, fallbackPort, nil
	}
	return "", "", fmt.Errorf("não foi possível determinar porta numérica mapeada do container (saída: %q)", strings.TrimSpace(raw))
}

// StartDockerDev starts an ephemeral local PostgreSQL container via Docker or Podman
// for a docker:// dev URL (CFG-17), waits until PostgreSQL accepts connections, and
// returns the local postgres:// DSN along with an idempotent cleanup function.
func StartDockerDev(ctx context.Context, rawURL string, opts DockerDevOptions) (string, func(), error) {
	spec, err := ParseDockerDevURL(rawURL)
	if err != nil {
		return "", nil, err
	}
	runtime := strings.ToLower(strings.TrimSpace(opts.Runtime))
	if runtime == "" {
		runtime, err = DetectContainerRuntime(opts.LookPath)
		if err != nil {
			return "", nil, err
		}
	} else if runtime != "docker" && runtime != "podman" {
		return "", nil, fmt.Errorf("%w: runtime inválido %q (use docker ou podman)", ErrContainerRuntimeUnavailable, runtime)
	}
	runner := opts.Runner
	if runner == nil {
		runner = defaultDockerRunner
	}
	readyCheck := opts.ReadyCheck
	if readyCheck == nil {
		readyCheck = defaultPGReadyCheck
	}
	readyTimeout := opts.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = 45 * time.Second
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = 250 * time.Millisecond
	}

	var pwBytes [16]byte
	if _, err := rand.Read(pwBytes[:]); err != nil {
		return "", nil, fmt.Errorf("docker dev: falha ao gerar senha efêmera: %w", err)
	}
	password := hex.EncodeToString(pwBytes[:])

	var nameBytes [6]byte
	if _, err := rand.Read(nameBytes[:]); err != nil {
		return "", nil, fmt.Errorf("docker dev: falha ao gerar nome efêmero: %w", err)
	}
	containerName := "stratum-dev-" + hex.EncodeToString(nameBytes[:])

	runArgs := []string{
		"run", "-d", "--rm",
		"--name", containerName,
		"-p", "127.0.0.1:0:5432",
		"-e", "POSTGRES_USER=postgres",
		"-e", "POSTGRES_PASSWORD",
		"-e", "POSTGRES_DB=" + spec.Database,
		"--", spec.Image,
	}
	var out []byte
	if opts.Runner == nil {
		out, err = runDockerWithEnv(ctx, runtime, []string{"POSTGRES_PASSWORD=" + password}, runArgs...)
	} else {
		out, err = runner(ctx, runtime, runArgs...)
	}
	if err != nil {
		// Best-effort cleanup in case ctx was canceled after daemon created the container.
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = runner(cctx, runtime, "rm", "-f", containerName)
		cancel()
		return "", nil, fmt.Errorf("docker dev: falha ao iniciar container %s: %w", spec.Image, err)
	}
	containerID := strings.TrimSpace(string(out))
	if nl := strings.IndexAny(containerID, "\r\n"); nl >= 0 {
		containerID = strings.TrimSpace(containerID[:nl])
	}
	if containerID == "" {
		containerID = containerName
	}

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _ = runner(cctx, runtime, "rm", "-f", containerID)
		})
	}

	portOut, err := runner(ctx, runtime, "port", containerID, "5432/tcp")
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("docker dev: falha ao consultar porta do container: %w", err)
	}
	hostAddr, hostPort, err := parseMappedHostPort(string(portOut))
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("docker dev: %w", err)
	}

	q := url.Values{}
	q.Set("sslmode", "disable")
	if spec.SearchPath != "" {
		q.Set("search_path", spec.SearchPath)
	}
	u := &url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword("postgres", password),
		Host:     hostAddr + ":" + hostPort,
		Path:     "/" + spec.Database,
		RawQuery: q.Encode(),
	}
	dsn := u.String()

	deadline := time.Now().Add(readyTimeout)
	curInterval := pollInterval
	if opts.PollInterval <= 0 {
		curInterval = 50 * time.Millisecond
	}
	var lastErr error
	for {
		if err := readyCheck(ctx, dsn); err == nil {
			return dsn, cleanup, nil
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			cleanup()
			return "", nil, fmt.Errorf("docker dev: timeout aguardando PostgreSQL em %s ficar pronto: %w", spec.Image, lastErr)
		}
		timer := time.NewTimer(curInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			cleanup()
			return "", nil, ctx.Err()
		case <-timer.C:
		}
		if opts.PollInterval <= 0 && curInterval < pollInterval {
			curInterval *= 2
			if curInterval > pollInterval {
				curInterval = pollInterval
			}
		}
	}
}
