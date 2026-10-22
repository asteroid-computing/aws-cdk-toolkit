// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The objects come first, then the images; TypeAll looks at both, and each other type at one.
func TestCollectTypes(t *testing.T) {
	for _, tc := range []struct {
		typ          AssetType
		objects      bool
		images       bool
		firstMessage string
	}{
		{TypeAll, true, true, "true true"},
		{TypeS3, true, false, "true false"},
		{TypeECR, false, true, "false true"},
	} {
		e := newEnv(t)
		e.defaultObjects()
		e.defaultImages()
		if err := e.collect(t, Options{Action: ActionPrint, Type: tc.typ}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("ListObjectsV2") > 0; got != tc.objects {
			t.Errorf("type %d: objects listed = %v, want %v", tc.typ, got, tc.objects)
		}
		if got := e.calls("ListImages") > 0; got != tc.images {
			t.Errorf("type %d: images listed = %v, want %v", tc.typ, got, tc.images)
		}
		if got := e.texts(iohost.LevelDebug); len(got) == 0 || got[0] != tc.firstMessage {
			t.Errorf("type %d: first debug message = %q, want %q", tc.typ, got, tc.firstMessage)
		}
		if tc.typ != TypeAll {
			continue
		}
		var order []string
		for _, c := range e.f.Calls() {
			if (c.Op == "ListObjectsV2" || c.Op == "ListImages") && (len(order) == 0 || order[len(order)-1] != c.Op) {
				order = append(order, c.Op)
			}
		}
		if !slices.Equal(order, []string{"ListObjectsV2", "ListImages"}) {
			t.Errorf("order = %q, want the objects, then the images", order)
		}
		if got := e.texts(iohost.LevelInfo); len(got) != 2 {
			t.Errorf("info messages = %q, want one for each pass", got)
		}
	}
}

// The zero action changes nothing and reports nothing eligible.
func TestCollectZeroAction(t *testing.T) {
	e := newEnv(t)
	e.defaultObjects()
	e.defaultImages()
	if err := e.collect(t, Options{RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	if got := e.calls("PutObjectTagging") + e.calls("DeleteObjectTagging") + e.calls("PutImage") + e.calls("BatchDeleteImage"); got != 0 {
		t.Errorf("tagging calls = %d, want 0", got)
	}
}

// The toolkit stack is named by the options; one that can't be found fails before anything is read.
func TestCollectToolkitStack(t *testing.T) {
	e := newEnv(t)
	err := e.collect(t, Options{Action: ActionPrint, ToolkitStackName: "Other"})
	if !errors.Is(err, &cdkerr.Error{Code: "BootstrapStackNotFound"}) {
		t.Errorf("error = %v, want BootstrapStackNotFound", err)
	}
	if got := e.calls("ListStacks"); got != 0 {
		t.Errorf("ListStacks calls = %d, want 0", got)
	}
	calls := e.f.CallsTo("DescribeStacks")
	if len(calls) == 0 || calls[0].Params.Get("StackName") != "Other" {
		t.Errorf("DescribeStacks calls = %+v, want them for Other", calls)
	}
}

// TestCollectErrorShapes pins M.3-D5's fix: a failed first read is StackRefreshFailed, an error before a pass's batches is GarbageCollectionFailed, and one in them is wrapped twice, each keeping its cause, so that errors.As finds it, where upstream's keep only its text, stringified at each wrapping, as the upstream column shows.
func TestCollectErrorShapes(t *testing.T) {
	validation := `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>no</Message></Error></ErrorResponse>`
	for _, tc := range []struct {
		name     string
		setup    func(e *testEnv)
		codes    []string // the toolkit errors' codes, outermost first
		cause    string   // the AWS error's code at the bottom, if any
		upstream string
	}{
		{"stacks unreadable", func(e *testEnv) { e.f.OnError("ListStacks", http.StatusBadRequest, validation) }, []string{"StackRefreshFailed"}, "ValidationError", "StackRefreshFailed: Error refreshing stacks: ValidationError: no"},
		{"no bucket output", func(e *testEnv) {
			e.cfn.EditStack("CDKToolkit", func(s *awsfake.FakeStack) { s.Outputs = s.Outputs[1:] })
		}, []string{"GarbageCollectionFailed", "MissingBootstrapStackOutput"}, "", "GarbageCollectionFailed: MissingBootstrapStackOutput: The CDK toolkit stack (CDKToolkit) does not have an output named BucketName. Use 'cdk bootstrap' to correct this."},
		{"bucket uncountable", func(e *testEnv) {
			e.f.OnError("ListObjectsV2", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
		}, []string{"GarbageCollectionFailed"}, "AccessDenied", "GarbageCollectionFailed: AccessDenied: Access Denied"},
		{"tags unreadable", func(e *testEnv) {
			e.f.OnError("GetObjectTagging", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
		}, []string{"GarbageCollectionFailed", "S3GarbageCollectionFailed"}, "AccessDenied", "GarbageCollectionFailed: S3GarbageCollectionFailed: AccessDenied: Access Denied"},
		{"no repository output", func(e *testEnv) {
			e.cfn.EditStack("CDKToolkit", func(s *awsfake.FakeStack) { s.Outputs = slices.Delete(slices.Clone(s.Outputs), 1, 2) })
		}, []string{"GarbageCollectionFailed", "MissingBootstrapStackOutput"}, "", "GarbageCollectionFailed: MissingBootstrapStackOutput: The CDK toolkit stack (CDKToolkit) does not have an output named ImageRepositoryName. Use 'cdk bootstrap' to correct this."},
		{"images undescribable", func(e *testEnv) {
			e.f.OnError("DescribeImages", http.StatusBadRequest, `{"__type":"RepositoryNotFoundException","message":"gone"}`)
		}, []string{"GarbageCollectionFailed", "EcrGarbageCollectionFailed"}, "RepositoryNotFoundException", "GarbageCollectionFailed: EcrGarbageCollectionFailed: RepositoryNotFoundException: gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.defaultObjects()
			e.defaultImages()
			tc.setup(e)
			err := e.collect(t, Options{Action: ActionTag, RollbackBufferDays: 1})
			if got := toolkitCodes(err); !slices.Equal(got, tc.codes) {
				t.Fatalf("error = %v, codes %q, want %q", err, got, tc.codes)
			}
			ae, ok := errors.AsType[smithy.APIError](err)
			if tc.cause != "" && (!ok || ae.ErrorCode() != tc.cause) {
				t.Errorf("error = %#v, want it to keep its cause, %s", err, tc.cause)
			}
			if tc.cause == "" && ok {
				t.Errorf("error = %#v, want no AWS error", err)
			}
		})
	}
}

// toolkitCodes returns the codes of the toolkit errors in err's chain, outermost first.
func toolkitCodes(err error) []string {
	var codes []string
	for ; err != nil; err = errors.Unwrap(err) {
		if ce, ok := err.(*cdkerr.Error); ok {
			codes = append(codes, ce.Code)
		}
	}
	return codes
}

// TestFailed pins M.3-D5's fix: an error keeps its cause and its text, where upstream's becomes the text "<name>: <message>", here "AccessDenied: Access Denied", its cause lost.
func TestFailed(t *testing.T) {
	cause := &smithy.GenericAPIError{Code: "AccessDenied", Message: "Access Denied"}
	err := failed("S3GarbageCollectionFailed", "", cause)
	if err.Error() != cause.Error() || !errors.Is(err, cause) || !errors.Is(err, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "S3GarbageCollectionFailed"}) {
		t.Errorf("failed = %#v", err)
	}
	err = failed("GarbageCollectionFailed", "", err)
	if !errors.Is(err, cause) || !slices.Equal(toolkitCodes(err), []string{"GarbageCollectionFailed", "S3GarbageCollectionFailed"}) {
		t.Errorf("failed twice = %#v", err)
	}
	if err := failed("StackRefreshFailed", "Error refreshing stacks", context.Canceled); !errors.Is(err, context.Canceled) || err.Error() != "Error refreshing stacks: context canceled" {
		t.Errorf("failed with a message = %v", err)
	}
}

// TestCollectRefusesNegativeBuffers pins M.3-D4's fix: a negative buffer fails before anything is sent, naming the option, where upstream takes a negative rollback buffer as none, and a negative created buffer as a cutoff after the start, which protects nothing.
func TestCollectRefusesNegativeBuffers(t *testing.T) {
	for _, tc := range []struct {
		opts Options
		want string
	}{
		{Options{Action: ActionTag, RollbackBufferDays: -1}, "RollbackBufferDays must not be negative, got -1"},
		{Options{Action: ActionPrint, CreatedBufferDays: -0.5}, "CreatedBufferDays must not be negative, got -0.5"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			e := newEnv(t)
			e.defaultObjects()
			before := len(e.f.Calls())
			err := e.collect(t, tc.opts)
			if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindToolkit || err.Error() != tc.want {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if calls := e.f.Calls()[before:]; len(calls) != 0 {
				t.Errorf("calls %+v, want none", calls)
			}
			if msgs := e.rec.Messages(); len(msgs) != 0 {
				t.Errorf("messages %+v, want none", msgs)
			}
		})
	}
}

// Cancelling a collection stops it before its next call, and its error is the context's.
func TestCollectCancelled(t *testing.T) {
	for _, op := range []string{"ListStacks", "GetObjectTagging", "PutObjectTagging", "ListImages", "PutImage"} {
		t.Run(op, func(t *testing.T) {
			e := newEnv(t)
			e.defaultObjects()
			e.defaultImages()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				e.f.Handle(op, func(c awsfake.Call) awsfake.Response {
					cancel()
					return awsfake.Response{Status: http.StatusInternalServerError}
				})
				before := len(e.f.Calls())
				err := Collect(ctx, iohelper.New(e.rec, iohost.ActionGC), envOf(), e.f.ConfigFor(region), Options{Action: ActionTag, RollbackBufferDays: 1})
				if !errors.Is(err, context.Canceled) {
					t.Errorf("error = %v, want the context's", err)
				}
				calls := e.f.Calls()[before:]
				if last := calls[len(calls)-1]; last.Op != op {
					t.Errorf("last call = %s, want %s", last.Op, op)
				}
			})
		})
	}
}

// TestCollectFailsAfterAFailedRefresh pins M.3-D8's fix: a batch that would wait for a refresh, the last being more than 10 minutes old, fails at once when a background refresh has failed, StackRefreshFailed with its cause, and no further batch is read, where upstream's wait times out 10 minutes later, at 21 minutes, with StackRefreshTimeout.
func TestCollectFailsAfterAFailedRefresh(t *testing.T) {
	for _, tc := range []struct {
		typ      AssetType
		listOp   string
		list     func(e *testEnv) func(awsfake.Call) awsfake.Response
		passCode string
	}{
		{TypeS3, "ListObjectsV2", func(e *testEnv) func(awsfake.Call) awsfake.Response { return e.bucket.list }, "S3GarbageCollectionFailed"},
		{TypeECR, "ListImages", func(e *testEnv) func(awsfake.Call) awsfake.Response { return e.repo.listImages }, "EcrGarbageCollectionFailed"},
	} {
		t.Run(tc.listOp, func(t *testing.T) {
			e := newEnv(t)
			e.bucket.add(&fakeObject{key: "qqq", modified: new(daysAgo(10))})
			e.repo.add(&fakeImage{digest: "d", tags: []string{"qqq"}, pushed: secondsAgo(10)})
			synctest.Test(t, func(t *testing.T) {
				var listings int
				list := tc.list(e)
				e.f.Handle(tc.listOp, func(c awsfake.Call) awsfake.Response {
					if listings++; listings == 2 {
						time.Sleep(11 * time.Minute) // reading takes 11 minutes
					}
					return list(c)
				})
				var refreshes int
				e.f.Handle("ListStacks", func(c awsfake.Call) awsfake.Response {
					if refreshes++; refreshes > 1 {
						return awsfake.Response{Status: http.StatusBadRequest, Body: `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>no</Message></Error></ErrorResponse>`}
					}
					return e.cfn.Serve(c)
				})
				err := Collect(t.Context(), iohelper.New(e.rec, iohost.ActionGC), envOf(), e.f.ConfigFor(region), Options{Action: ActionPrint, Type: tc.typ})
				if got, want := toolkitCodes(err), []string{"GarbageCollectionFailed", tc.passCode, "StackRefreshFailed"}; !slices.Equal(got, want) {
					t.Errorf("error = %v, codes %q, want %q", err, got, want)
				}
				if ae, ok := errors.AsType[smithy.APIError](err); !ok || ae.ErrorCode() != "ValidationError" {
					t.Errorf("error = %#v, want it to keep the refresh's cause", err)
				}
				if elapsed := time.Since(epoch); elapsed != 11*time.Minute {
					t.Errorf("elapsed %v, want 11 minutes, to read, and no wait", elapsed)
				}
				if listings != 2 {
					t.Errorf("%s calls = %d, want 2, with no batch read after the failure", tc.listOp, listings)
				}
				if refreshes != 2 {
					t.Errorf("ListStacks calls = %d, want 2: the first read and the refresh that failed", refreshes)
				}
			})
		})
	}
}

// The background refresh stops when the collection returns, though its context lives on.
func TestCollectStopsRefreshing(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		if err := Collect(t.Context(), iohelper.New(e.rec, iohost.ActionGC), envOf(), e.f.ConfigFor(region), Options{Action: ActionPrint}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if got := e.calls("ListStacks"); got != 1 {
			t.Errorf("ListStacks calls = %d, want only the first read", got)
		}
	})
}

// A batch read more than 10 minutes after the last refresh waits for the next, and goes on when it lands.
func TestCollectWaitsForTheNextRefresh(t *testing.T) {
	e := newEnv(t)
	e.bucket.add(&fakeObject{key: "qqq", modified: new(daysAgo(10))})
	synctest.Test(t, func(t *testing.T) {
		var listings int
		e.f.Handle("ListObjectsV2", func(c awsfake.Call) awsfake.Response {
			if listings++; listings == 2 {
				time.Sleep(11 * time.Minute)
			}
			return e.bucket.list(c)
		})
		var mu sync.Mutex
		refreshes := 0
		e.f.Handle("ListStacks", func(c awsfake.Call) awsfake.Response {
			mu.Lock()
			refreshes++
			n := refreshes
			mu.Unlock()
			if n == 2 {
				time.Sleep(10 * time.Minute) // the refresh at 5 minutes lands at 15
			}
			return e.cfn.Serve(c)
		})
		if err := Collect(t.Context(), iohelper.New(e.rec, iohost.ActionGC), envOf(), e.f.ConfigFor(region), Options{Action: ActionPrint, Type: TypeS3}); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(epoch); elapsed != 15*time.Minute {
			t.Errorf("elapsed %v, want 15 minutes, when the refresh landed", elapsed)
		}
	})
}
