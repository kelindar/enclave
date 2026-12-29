package prreview

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/examples/internal/demo"
	env "github.com/kelindar/enclave/internal/demoenv"
)

var coverageTotal = regexp.MustCompile(`(?m)^total:\s+\(statements\)\s+([0-9]+(?:\.[0-9]+)?%)\s*$`)

type report struct {
	exitCode int
	coverage string
	noModule bool
}

type Sandbox struct {
	Configure     func(context.Context, *enclave.Sandbox) error
	Provider      enclave.Provider
	RecoveryInput string
	Workspace     string // Defaults to /tmp.
	Offline       bool   // Resolve dependencies from the sandbox's cache or vendor directory.
}

func Main(command string, connect func(env.Env) Sandbox, required ...string) {
	log.SetFlags(0)
	post := flag.Bool("post", false, "submit the test summary as a GitHub PR review")
	sourceGit := flag.String("source-git", "", "read the exact PR commit from this local Git repository")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: %s [options] https://github.com/OWNER/REPO/pull/NUMBER\n", command)
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	pr := env.ValueOrExit(parsePullURL(flag.Arg(0)))
	values := env.MustLoadEnv(required...)
	token := values.Get("GITHUB_TOKEN")
	if *post && token == "" {
		log.Fatal("set GITHUB_TOKEN to post a review")
	}
	gh := newGitHub(token)
	source := gh.archive
	if *sourceGit != "" {
		source = gitSource(*sourceGit)
	}
	result := env.ValueOrExit(run(connect(values), gh, pr, *post, source))
	if result.exitCode != 0 {
		os.Exit(1)
	}
}

func GoModuleHosts() []string {
	return []string{"proxy.golang.org", "sum.golang.org", "storage.googleapis.com"}
}

type openSource func(context.Context, pullHead) (io.ReadCloser, error)

func run(box Sandbox, gh githubClient, pr pullRequest, post bool, source openSource) (report, error) {
	var result report
	workspace := cmp.Or(box.Workspace, "/tmp")
	sourceDir := path.Join(workspace, "enclave-pr")
	archive := path.Join(workspace, "enclave-pr.tar.gz")
	profile := path.Join(workspace, "enclave-pr.cover")
	lookup, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	head, err := gh.head(lookup, pr)
	if err != nil {
		return result, err
	}
	err = demo.WithSandbox(box.Provider, box.RecoveryInput, func(ctx context.Context, client *enclave.Sandbox) error {
		if box.Configure != nil {
			if err := box.Configure(ctx, client); err != nil {
				return err
			}
		}
		ref := client.Ref()
		fmt.Printf("Testing PR #%s at %s on %s\n", pr.number, head.sha, ref.Provider)
		goModule, err := stageSource(ctx, client, source, head, sourceDir, archive)
		if err != nil {
			return err
		}
		result.noModule = !goModule
		if goModule {
			result, err = testSource(ctx, box, client, sourceDir, profile)
			if err != nil {
				return err
			}
		}
		summary := result.summary(head.sha, ref)
		fmt.Println(summary)
		if post {
			id, err := gh.publish(ctx, pr, head.sha, summary)
			if err != nil {
				return err
			}
			fmt.Printf("Posted review %d\n", id)
		}
		return nil
	})
	return result, err
}

func stageSource(ctx context.Context, client *enclave.Sandbox, source openSource, head pullHead, sourceDir, archive string) (bool, error) {
	body, err := source(ctx, head)
	if err != nil {
		return false, err
	}
	defer body.Close()
	if err := client.File(archive).Write(ctx, body); err != nil {
		return false, fmt.Errorf("upload source archive: %w", err)
	}
	setup, err := client.Exec(ctx, enclave.Command{Argv: []string{
		"sh", "-ec", `mkdir "$1"; tar -xzf "$2" --strip-components=1 -C "$1"; if [ -f "$1/go.mod" ]; then go version >&2; printf 'go-module\n'; fi`,
		"stage-source", sourceDir, archive,
	}})
	if err != nil {
		return false, fmt.Errorf("prepare source: %w", err)
	}
	if setup.ExitCode == nil || *setup.ExitCode != 0 {
		return false, fmt.Errorf("prepare source: expected an extractable archive and a Go toolchain if go.mod exists: %s", strings.TrimSpace(string(setup.Stderr)))
	}
	return strings.TrimSpace(string(setup.Stdout)) == "go-module", nil
}

func testSource(ctx context.Context, box Sandbox, client *enclave.Sandbox, sourceDir, profile string) (report, error) {
	proxy := "https://proxy.golang.org"
	if box.Offline {
		proxy = "off"
	}
	cmd := enclave.Command{
		Dir: sourceDir,
		Env: map[string]string{"GOPROXY": proxy, "GOWORK": "off"},
	}
	cmd.Argv = []string{"go", "test", "-count=1", "-timeout=2m", "-coverprofile=" + profile, "./..."}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	tests, err := client.Exec(ctx, cmd)
	cmd.Stdout, cmd.Stderr = nil, nil
	if err != nil {
		return report{}, fmt.Errorf("run Go tests: %w", err)
	}
	if tests.ExitCode == nil {
		return report{}, errors.New("sandbox did not report a test exit code")
	}
	result := report{exitCode: *tests.ExitCode}
	if result.exitCode != 0 {
		return result, nil
	}

	cmd.Argv = []string{
		"sh", "-ec", `go tool cover -func="$1" > "$1.functions"; tail -n 1 "$1.functions"`,
		"summarize-coverage", profile,
	}
	coverage, err := client.Exec(ctx, cmd)
	if err != nil {
		return report{}, fmt.Errorf("read statement coverage: %w", err)
	}
	if coverage.ExitCode == nil || *coverage.ExitCode != 0 || coverage.StdoutTruncated {
		fmt.Fprintln(os.Stderr, "Could not compute total statement coverage")
		return result, nil
	}
	if match := coverageTotal.FindSubmatch(coverage.Stdout); match != nil {
		result.coverage = string(match[1])
	}
	return result, nil
}

func (r report) summary(sha string, ref enclave.Ref) string {
	activity := "Ran `go test ./...` in a remote sandbox"
	status := "passed"
	if r.exitCode != 0 {
		status = fmt.Sprintf("failed (exit %d)", r.exitCode)
	}
	if r.noModule {
		activity = "Unpacked the PR source successfully in a remote sandbox"
		status = "skipped (no root `go.mod`)"
	}
	coverage := cmp.Or(r.coverage, "unavailable")
	return fmt.Sprintf("%s at `%s`.\n\n**Tests:** %s\n\n**Statement coverage:** %s\n\n**Sandbox provider:** `%s`\n\n**Sandbox ID:** `%s`", activity, sha, status, coverage, ref.Provider, ref.ID)
}
