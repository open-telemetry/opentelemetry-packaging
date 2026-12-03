// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

// download stages a package on disk, without the metadata reader's memory/size
// limit. Every retry replaces the partial local file; no bytes reach the bucket.
func (s *Source) download(ctx context.Context, repo string, pkg Package, destination string) error {
	f, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = s.fromOrigins(ctx, repo, pkg.Path, func(target string) error {
		return s.get(ctx, target, func(body io.Reader) error {
			if err := f.Truncate(0); err != nil {
				return err
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return err
			}
			hash := sha256.New()
			size, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(body, pkg.Size))
			if err != nil {
				return err
			}
			if size != pkg.Size {
				return fmt.Errorf("%w: package size mismatch", errInconsistent)
			}
			// Read at most one extra byte to reject oversized responses, even
			// when the server does not send a Content-Length header.
			extra, err := io.CopyN(io.Discard, body, 1)
			if extra != 0 {
				return fmt.Errorf("%w: package exceeds indexed size", errInconsistent)
			}
			if !errors.Is(err, io.EOF) {
				return err
			}
			if hex.EncodeToString(hash.Sum(nil)) != pkg.SHA256 {
				return fmt.Errorf("%w: package SHA256 mismatch", errInconsistent)
			}
			return nil
		})
	})
	return errors.Join(err, f.Close())
}
