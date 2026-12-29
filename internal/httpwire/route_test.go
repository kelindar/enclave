package httpwire

import (
	"errors"
	"net/url"
	"testing"

	sandbox "github.com/kelindar/enclave/internal/driver"
)

func TestRouteValidation(t *testing.T) {
	base := Route{Path: "/boxes"}
	query := url.Values{"path": {"/bytes"}}
	valid := base.Child("/", "a b", "route box").Append("/files").WithQuery(query)
	if valid.Err != nil || valid.Path != "/boxes/a%20b/files?path=%2Fbytes" {
		t.Fatalf("valid route: %+v", valid)
	}

	first := errors.New("invalid input")
	rejected := base.Check(first).Child("/", "..", "route box").Append("/files").WithQuery(query)
	if rejected.Err != first || rejected.Path != base.Path {
		t.Fatalf("rejected route: %+v", rejected)
	}

	invalid := base.Child("/", "a/b", "route box")
	var failure *sandbox.Error
	if !errors.As(invalid.Err, &failure) || failure.Kind != sandbox.ErrInvalid || failure.Outcome != sandbox.NotDispatched || invalid.Path != base.Path {
		t.Fatalf("invalid child: %+v", invalid)
	}
}
