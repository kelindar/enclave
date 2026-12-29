package upstash

import (
	"context"
	"net/http"
	"strings"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
)

type Schedule struct {
	ID            string   `json:"id"`
	BoxID         string   `json:"box_id"`
	Type          string   `json:"type"`
	Cron          string   `json:"cron"`
	Command       []string `json:"command"`
	Folder        string   `json:"folder"`
	Status        string   `json:"status"`
	LastRunAt     int64    `json:"last_run_at"`
	LastRunStatus string   `json:"last_run_status"`
	TotalRuns     int64    `json:"total_runs"`
	TotalFailures int64    `json:"total_failures"`
}
type ScheduleOptions struct {
	Cron    string   `json:"cron"`
	Command []string `json:"command"`
	Folder  string   `json:"folder,omitempty"`
}
type ScheduleUpdate struct {
	Cron    *string   `json:"cron,omitempty"`
	Command *[]string `json:"command,omitempty"`
	Folder  *string   `json:"folder,omitempty"`
}

func (c *Client) CreateSchedule(ctx context.Context, ref sandbox.SandboxRef, opts ScheduleOptions) (Schedule, error) {
	target := (route{}).RejectIf(strings.TrimSpace(opts.Cron) == "", "validate Upstash cron", "").
		Check(sandbox.ValidateCommand(sandbox.Command{Argv: opts.Command, Dir: opts.Folder}))
	return boxValue[Schedule](c, ctx, http.MethodPost, boxRoute(ref, target.Err).Append("/schedules"), struct {
		Type string `json:"type"`
		ScheduleOptions
	}{"exec", opts})
}
func (c *Client) ListSchedules(ctx context.Context, ref sandbox.SandboxRef) ([]Schedule, error) {
	schedules, err := boxValue[[]Schedule](c, ctx, http.MethodGet, boxRoute(ref).Append("/schedules"), nil)
	if err != nil {
		return nil, err
	}
	commands := schedules[:0]
	for _, schedule := range schedules {
		if schedule.Type == "exec" {
			commands = append(commands, schedule)
		}
	}
	return commands, nil
}
func (c *Client) GetSchedule(ctx context.Context, ref sandbox.SandboxRef, id string) (Schedule, error) {
	schedule, err := boxValue[Schedule](c, ctx, http.MethodGet, scheduleRoute(ref, id), nil)
	if err != nil {
		return schedule, err
	}
	if schedule.Type != "exec" {
		return Schedule{}, &sandbox.Error{Op: "inspect Upstash command schedule", Kind: sandbox.ErrUnsupported, Outcome: sandbox.NotDispatched}
	}
	return schedule, nil
}
func (c *Client) UpdateSchedule(ctx context.Context, ref sandbox.SandboxRef, id string, update ScheduleUpdate) (Schedule, error) {
	target := c.execScheduleRoute(ctx, ref, id)
	return boxValue[Schedule](c, ctx, http.MethodPatch, target, update)
}
func (c *Client) PauseSchedule(ctx context.Context, ref sandbox.SandboxRef, id string) error {
	return c.mutateSchedule(ctx, ref, id, http.MethodPost, "/pause")
}
func (c *Client) ResumeSchedule(ctx context.Context, ref sandbox.SandboxRef, id string) error {
	return c.mutateSchedule(ctx, ref, id, http.MethodPost, "/resume")
}
func (c *Client) DeleteSchedule(ctx context.Context, ref sandbox.SandboxRef, id string) error {
	return c.mutateSchedule(ctx, ref, id, http.MethodDelete, "")
}
func (c *Client) mutateSchedule(ctx context.Context, ref sandbox.SandboxRef, id, method, suffix string) error {
	target := c.execScheduleRoute(ctx, ref, id).Append(suffix)
	return c.doJSON(ctx, method, target, nil, nil)
}
func (c *Client) execScheduleRoute(ctx context.Context, ref sandbox.SandboxRef, id string) route {
	_, err := c.GetSchedule(ctx, ref, id)
	return scheduleRoute(ref, id).Check(err)
}
func scheduleRoute(ref sandbox.SandboxRef, id string) route {
	target := (route{}).RejectIf(!httpwire.ValidSegment(id), "validate Upstash schedule ID", "")
	return boxRoute(ref, target.Err).Append("/schedules/" + pathID(id))
}
