package prreview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

func gitSource(repo string) openSource {
	return func(ctx context.Context, head pullHead) (io.ReadCloser, error) {
		file, err := os.CreateTemp("", "enclave-pr-*.tar.gz")
		if err != nil {
			return nil, err
		}
		archive := &gitArchive{File: file}
		cmd := exec.CommandContext(ctx, "git", "-C", repo, "archive", "--format=tar.gz", "--prefix=source/", head.sha)
		cmd.Stdout = file
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, errors.Join(fmt.Errorf("archive PR commit %s from local Git: %w", head.sha, err), archive.Close())
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, errors.Join(err, archive.Close())
		}
		return archive, nil
	}
}

type gitArchive struct{ *os.File }

func (a *gitArchive) Close() error {
	return errors.Join(a.File.Close(), os.Remove(a.Name()))
}
