// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package notices

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// How long the cache keeps what its source returned.
const (
	successTTL = time.Hour
	failureTTL = time.Minute
)

// Source is where a [Cache] gets notices from.
type Source interface {
	Fetch(ctx context.Context) ([]Notice, error)
}

// Cache keeps the notices its Source returns in a file: upstream's CachedDataSource.
type Cache struct {
	IO *iohelper.Helper

	// File holds the cache, in the CDK CLI's notices.json format; empty means no file, so every Fetch asks the Source.
	File string

	Source Source

	// Force asks the Source even when the cache is fresh.
	Force bool
}

// cached is the CDK CLI's notices.json.
type cached struct {
	Expiration float64          `json:"expiration"` // in milliseconds since the epoch
	Notices    []jsontext.Value `json:"notices"`
}

// Fetch returns the cached notices while they are fresh, and otherwise asks the Source and caches what it returns for an hour.
// When the Source fails, Fetch caches no notices for a minute, in place of what the cache held, and fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] and Code "NoticesFetchFailed", whose cause is the Source's error (M.7-D7).
// A cancelled ctx isn't a failure of the Source: the cache is left as it was, and the error satisfies errors.Is(err, ctx.Err()) (M.7-D11).
// A cache file that can't be read or written is a debug message.
func (c *Cache) Fetch(ctx context.Context) ([]Notice, error) {
	expiration, notices, err := c.load(ctx)
	if err != nil {
		return nil, err
	}
	if !expired(expiration) && !c.Force {
		return notices, c.IO.Debugf(ctx, "Reading cached notices from %s", c.File)
	}
	notices, err = c.Source.Fetch(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		if derr := c.IO.Debugf(ctx, "Could not refresh notices: %v", err); derr != nil {
			return nil, derr
		}
		if serr := c.save(ctx, failureTTL, nil); serr != nil {
			return nil, serr
		}
		return nil, toolkitError("NoticesFetchFailed", "Failed to load CDK notices. Please try again later.", err)
	}
	return notices, c.save(ctx, successTTL, notices)
}

// load reads the cache file, as upstream's load does: a file that doesn't exist, or can't be found, is an empty, expired cache, and so, with a debug message, is one that can't be read.
// It fails only with the host's error.
func (c *Cache) load(ctx context.Context) (float64, []Notice, error) {
	if _, err := os.Stat(c.File); err != nil {
		return 0, nil, nil // upstream's existsSync is false, as it is for no file at all
	}
	b, err := os.ReadFile(c.File)
	var doc cached
	var notices []Notice
	if err == nil {
		err = json.Unmarshal(b, &doc)
	}
	if err == nil {
		notices, err = parseNoticeList(doc.Notices)
	}
	if err != nil {
		return 0, nil, c.IO.Debugf(ctx, "Failed to load notices from cache: %v", err)
	}
	return doc.Expiration, notices, nil
}

// save writes notices to the cache file, to expire ttl from now; a failure to write it is a debug message.
// Each notice is written as it was received, so that no field is lost.
func (c *Cache) save(ctx context.Context, ttl time.Duration, notices []Notice) error {
	if c.File == "" {
		return nil
	}
	doc := cached{Expiration: expiration(ttl)} // no notices are written as [], as encoding/json/v2 writes a nil slice
	for _, n := range notices {
		doc.Notices = append(doc.Notices, n.Raw)
	}
	if err := writeJSON(c.File, doc); err != nil {
		return c.IO.Debugf(ctx, "Failed to store notices in the cache: %v", err)
	}
	return nil
}
