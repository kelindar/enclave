package upstash

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strings"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/httpwire"
)

func (c *Client) WriteFile(ctx context.Context, ref sandbox.SandboxRef, file string, src io.Reader) error {
	const op = "upload Upstash file"
	target, resolved := fileRoute(ref, file, "/files/upload")
	if target = target.RejectIf(src == nil || resolved == "/" || strings.ContainsAny(resolved, "\r\n"), op, ""); target.Err != nil {
		return target.Err
	}
	var fields bytes.Buffer
	form := multipart.NewWriter(&fields)
	_ = form.WriteField("paths", resolved)
	_, _ = form.CreateFormFile("files", path.Base(resolved))
	prefixSize := fields.Len()
	_ = form.Close()
	prefix, suffix := fields.Bytes()[:prefixSize], fields.Bytes()[prefixSize:]
	body := io.MultiReader(bytes.NewReader(prefix), src, bytes.NewReader(suffix))
	return httpwire.DiscardReply(c.request(ctx, http.MethodPost, target, form.FormDataContentType(), body, op))
}

func (c *Client) ReadFile(ctx context.Context, ref sandbox.SandboxRef, file string, dst io.Writer) error {
	const op = "download Upstash file"
	target, resolved := fileRoute(ref, file, "/files/download")
	target = target.RejectIf(dst == nil, op, "").WithQuery(url.Values{"folder": {resolved}})
	resp, err := c.request(ctx, http.MethodGet, target, "", nil, op)
	return httpwire.CopyReply(resp, err, dst, &sandbox.Error{Op: op})
}

func (c *Client) ReadBase64File(ctx context.Context, ref sandbox.SandboxRef, path string, dst io.Writer) error {
	const op = "read upstash file"
	resolved, err := resolvePath(path)
	target := boxRoute(ref).RejectIf(dst == nil, op, "").Check(err).Append("/files/read").
		WithQuery(url.Values{"path": {resolved}, "encoding": {"base64"}})
	var data struct {
		Content string `json:"content"`
	}
	resp, err := c.request(ctx, http.MethodGet, target, "", nil, op)
	failure := sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Confirmed}
	limit := c.maxFileBytes*2 + 4096
	if err := httpwire.DecodeJSONReply(resp, err, &data, failure, httpwire.JSONReplyOptions{Limit: &limit}); err != nil {
		return err
	}
	content, err := base64.StdEncoding.DecodeString(data.Content)
	if err != nil {
		failure.Cause = err
		return &failure
	}
	if int64(len(content)) > c.maxFileBytes {
		return &sandbox.Error{Op: op, Kind: sandbox.ErrInvalid, Outcome: sandbox.Confirmed}
	}
	if err := execwire.Write(dst, content); err != nil {
		return fmt.Errorf("read upstash file: %w", err)
	}
	return nil
}

func (c *Client) WriteBase64File(ctx context.Context, ref sandbox.SandboxRef, path string, src io.Reader) error {
	const op = "write upstash file"
	target, resolved := fileRoute(ref, path, "/files/write")
	if target = target.RejectIf(src == nil, op, ""); target.Err != nil {
		return target.Err
	}
	content, err := io.ReadAll(io.LimitReader(src, c.maxFileBytes+1))
	if err != nil {
		return fmt.Errorf("read upstash file source: %w", err)
	}
	if int64(len(content)) > c.maxFileBytes {
		return httpwire.Invalid(op)
	}
	body := map[string]string{
		"path":     resolved,
		"content":  base64.StdEncoding.EncodeToString(content),
		"encoding": "base64",
	}
	return c.doJSON(ctx, http.MethodPost, target, body, nil)
}

func fileRoute(ref sandbox.SandboxRef, file, suffix string) (route, string) {
	resolved, err := resolvePath(file)
	return boxRoute(ref).Check(err).Append(suffix), resolved
}
