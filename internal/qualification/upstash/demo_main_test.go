package main

import (
	"context"
	"io"
	"os"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/internal/demo"
	"github.com/kelindar/enclave/internal/upstash"
)

// These examples are compile-checked API recipes. They intentionally have no
// Output block, so running go test does not contact Upstash.
func Example_upstash_files() {
	ctx, c, ref := upstashExample()
	_ = demo.Must(c.ListFiles(ctx, ref, "/workspace/home"))
	_ = demo.Must(c.StatFile(ctx, ref, "hello.txt", true))
	demo.Check(c.Mkdir(ctx, ref, "tmp", true))
	demo.Check(c.RenameFile(ctx, ref, "tmp/old", "tmp/new"))
	demo.Check(c.RemoveFile(ctx, ref, "tmp", true))
	demo.Check(c.UpdateNetworkPolicy(ctx, ref, upstash.NetworkPolicy{Mode: "deny-all"}))
	_ = demo.Must(c.CreatePreview(ctx, ref, upstash.PreviewOptions{Port: 8080}))
	_ = demo.Must(c.ListPreviews(ctx, ref))
	demo.Check(c.DeletePreview(ctx, ref, 8080))
	demo.Check(c.WriteBase64File(ctx, ref, "blob", io.LimitReader(os.Stdin, 1<<20)))
	demo.Check(c.ReadBase64File(ctx, ref, "blob", io.Discard))
}

func Example_upstash_snapshotsAndSchedules() {
	ctx, c, ref := upstashExample()
	snapshot := demo.Must(c.CreateSnapshot(ctx, ref, "before-change"))
	_ = demo.Must(c.ListSnapshots(ctx, ref))
	restored := demo.Must(c.CreateFromSnapshot(ctx, snapshot.ID, upstash.RestoreOptions{
		NetworkPolicy: &upstash.NetworkPolicy{Mode: "deny-all"},
	}))
	demo.Check(c.Delete(ctx, restored))
	demo.Check(c.DeleteSnapshot(ctx, ref, snapshot.ID))

	schedule := demo.Must(c.CreateSchedule(ctx, ref, upstash.ScheduleOptions{
		Cron: "*/5 * * * *", Command: []string{"go", "test", "./..."},
	}))
	_ = demo.Must(c.ListSchedules(ctx, ref))
	_ = demo.Must(c.GetSchedule(ctx, ref, schedule.ID))
	_ = demo.Must(c.UpdateSchedule(ctx, ref, schedule.ID, upstash.ScheduleUpdate{Cron: new("0 * * * *")}))
	demo.Check(c.PauseSchedule(ctx, ref, schedule.ID))
	demo.Check(c.ResumeSchedule(ctx, ref, schedule.ID))
	demo.Check(c.DeleteSchedule(ctx, ref, schedule.ID))
}

func Example_upstash_browserAndGit() {
	ctx, c, ref := upstashExample()
	tab := demo.Must(c.CreateBrowserTab(ctx, ref, "https://example.com", upstash.BrowserTabOptions{}))
	_ = demo.Must(c.ListBrowserTabs(ctx, ref))
	_ = demo.Must(c.NavigateBrowserTab(ctx, ref, tab.ID, "https://example.com/docs"))
	_ = demo.Must(c.BrowserTabContent(ctx, ref, tab.ID))
	_ = demo.Must(c.ScreenshotBrowserTab(ctx, ref, tab.ID, upstash.BrowserScreenshotOptions{}))
	_ = demo.Must(c.ScreenshotBrowserTabBase64(ctx, ref, tab.ID, upstash.BrowserScreenshotOptions{FullPage: true}))
	_ = demo.Must(c.BrowserCDPURL(ctx, ref))
	_ = demo.Must(c.BrowserScreencastURL(ctx, ref, tab.ID))
	demo.Check(c.CloseBrowserTab(ctx, ref, tab.ID))

	demo.Check(c.GitClone(ctx, ref, upstash.GitCloneOptions{Repo: "owner/repo"}))
	_ = demo.Must(c.GitDiff(ctx, ref, "app"))
	_ = demo.Must(c.GitStatus(ctx, ref, "app"))
	_ = demo.Must(c.GitCommit(ctx, ref, upstash.GitCommitOptions{Message: "change"}))
	_ = demo.Must(c.GitUpdateConfig(ctx, ref, upstash.GitConfigUpdate{UserName: "Example"}))
	demo.Check(c.GitPush(ctx, ref, "main", "app"))
	_ = demo.Must(c.GitCreatePR(ctx, ref, upstash.GitPROptions{Title: "Change"}))
	_ = demo.Must(c.GitCreateIssue(ctx, ref, upstash.GitIssueOptions{Title: "Issue"}))
	_ = demo.Must(c.GitExec(ctx, ref, []string{"status"}, "app"))
	demo.Check(c.GitCheckout(ctx, ref, upstash.GitCheckoutOptions{Branch: "main"}))
}

func Example_upstash_nativeExecutionAndTerminal() {
	ctx, c, _ := upstashExample()
	ref := demo.Must(c.Create(ctx, sandbox.CreateOptions{}))
	defer func() { demo.Check(c.Delete(ctx, ref)) }()
	demo.Must(demo.WaitForProvisioning(ctx, c, ref))
	cmd := sandbox.Command{Argv: []string{"printf", "hello"}}
	demo.Must(c.ExecBuffered(ctx, ref, cmd))
	demo.Must(c.ExecCombinedStream(ctx, ref, cmd, io.Discard, io.Discard))
	demo.Must(c.ExecStream(ctx, ref, cmd, io.Discard, io.Discard))
	term := demo.Must(c.OpenTerminal(ctx, ref, sandbox.Command{Argv: []string{"sh"}}))
	defer func() { demo.Check(term.Close()) }()
	demo.Check(term.Resize(100, 30))
	demo.Must(term.Write([]byte("echo ready; exit\n")))
	demo.Must(io.Copy(os.Stdout, term))
	_, _ = term.ExitCode()
	demo.Must(c.ListBoxes(ctx, ""))
	if ref.Name != "" {
		demo.Must(c.ResolveName(ctx, ref.Name))
	}
	demo.Check(c.Pause(ctx, ref))
	demo.Check(c.Resume(ctx, ref))
}

func upstashExample() (context.Context, *upstash.Client, sandbox.SandboxRef) {
	client := demo.Must(demo.Upstash(nil))
	return context.Background(), client, sandbox.SandboxRef{Provider: upstash.Provider, ID: "example-box"}
}

func Example_upstash_attachedHeaders() {
	ctx, c, _ := upstashExample()
	ref := demo.Must(c.CreateWithHeaders(ctx, sandbox.CreateOptions{}, map[string]map[string]string{
		"gateway.example": {"Authorization": "Bearer example-token"},
	}))
	defer func() { demo.Check(c.Delete(ctx, ref)) }()
}
