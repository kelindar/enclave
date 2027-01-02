package sprites

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/httpwire"
)

// Fork creates a child from an explicit checkpoint. Only a verified terminal event supplies its ID.
func (c *Client) Fork(ctx context.Context, source, id, name string) (sandbox.SandboxRef, error) {
	name = strings.TrimSpace(name)
	if !validName(source) || !validName(name) || source == name || !utf8.ValidString(source) || !utf8.ValidString(name) {
		return sandbox.SandboxRef{}, httpwire.Invalid("fork Sprite")
	}
	if strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return sandbox.SandboxRef{}, httpwire.Invalid("select Sprite checkpoint")
	}
	recovery := sandbox.SandboxRef{Provider: provider, Name: name}
	target := route{Path: spritePath(source) + "/fork"}
	body := map[string]string{"id": id, "new_sprite_name": name}
	resp, err := c.requestJSON(ctx, http.MethodPost, target, body, "encode Sprite fork")
	if err != nil {
		return recovery, err
	}
	defer resp.Body.Close() //nolint:errcheck // Closing the stream cannot change a verified fork outcome.

	return readFork(resp, recovery)
}

func readFork(resp *http.Response, recovery sandbox.SandboxRef) (sandbox.SandboxRef, error) {
	failure := &sandbox.Error{
		Op: "fork Sprite", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown,
		RequestID: responseRequestID(resp), RetryAfter: httpwire.RetryAfter(resp.Header, time.Now()),
	}
	read := execwire.NDJSON(io.LimitReader(resp.Body, 8<<20), 1<<20)
	for {
		var event struct {
			Type   string         `json:"type"`
			Sprite spriteResource `json:"sprite"`
			Error  providerError  `json:"error"`
		}
		err := read(&event)
		switch {
		case errors.Is(err, io.EOF):
			failure.Cause = io.ErrUnexpectedEOF
		case err != nil:
			failure.Cause = err
		case event.Type == errorEvent:
			failure.Outcome, failure.Kind = event.Error.forkFailure()
			failure.RequestID = cmp.Or(failure.RequestID, event.Error.RequestID)
			failure.Cause = errors.New(event.Error.Message)
		case event.Type != "fork":
			continue
		case !validID(event.Sprite.ID) || event.Sprite.Name != recovery.Name:
			failure.Cause = errors.New("missing or mismatched fork identity")
		default:
			return event.Sprite.ref(), nil
		}
		return recovery, failure
	}
}

func (e providerError) forkFailure() (sandbox.Outcome, error) {
	switch e.Code {
	case "not_found":
		return sandbox.Rejected, sandbox.ErrNotFound
	case "conflict", "source_busy", "storage_busy":
		return sandbox.Rejected, sandbox.ErrConflict
	case "rate_limited", "fork_limit_reached", "org_limit_exceeded":
		return sandbox.Rejected, sandbox.ErrRateLimit
	default:
		return sandbox.Unknown, sandbox.ErrUnknown
	}
}
