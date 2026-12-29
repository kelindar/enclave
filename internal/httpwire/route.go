package httpwire

import (
	"errors"
	"io"
	"net/url"
	"strings"
)

// Route carries an escaped path and the first local validation error.
// The adapter checks Err before encoding a request or contacting the provider.
type Route struct {
	Path string
	Err  error
}

func (r Route) Append(suffix string) Route {
	if r.Err == nil {
		r.Path += suffix
	}
	return r
}

func (r Route) WithQuery(query url.Values) Route {
	return r.Append(QuerySuffix(query))
}

func (r Route) Check(err error) Route {
	if r.Err == nil {
		r.Err = err
	}
	return r
}

func (r Route) RejectIf(rejected bool, op, message string) Route {
	if rejected && r.Err == nil {
		failure := Invalid(op)
		if message != "" {
			failure.Cause = errors.New(message)
		}
		r.Err = failure
	}
	return r
}

func (r Route) Child(collection, id, op string) Route {
	return r.RejectIf(strings.TrimSpace(id) == "" || !ValidSegment(id), op, "identifier is invalid").
		Append(collection + url.PathEscape(id))
}

func (r Route) EncodeJSON(value any, op string) (io.Reader, error) {
	if r.Err != nil {
		return nil, r.Err
	}
	return JSONBody(value, op)
}
