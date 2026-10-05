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

// The errors' shapes mirror upstream's (M.3-D5, pending review): a failed first read is StackRefreshFailed, an error before a pass's batches is stringified once as GarbageCollectionFailed, and one in them twice; none keeps its cause.
func TestCollectErrorShapes(t *testing.T) {
	validation := `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>no</Message></Error></ErrorResponse>`
	for _, tc := range []struct {
		name  string
		setup func(e *testEnv)
		want  string
	}{
		{"stacks unreadable", func(e *testEnv) { e.f.OnError("ListStacks", http.StatusBadRequest, validation) }, "StackRefreshFailed: Error refreshing stacks: ValidationError: no"},
		{"no bucket output", func(e *testEnv) {
			e.cfn.EditStack("CDKToolkit", func(s *awsfake.FakeStack) { s.Outputs = s.Outputs[1:] })
		}, "GarbageCollectionFailed: MissingBootstrapStackOutput: The CDK toolkit stack (CDKToolkit) does not have an output named BucketName. Use 'cdk bootstrap' to correct this."},
		{"bucket uncountable", func(e *testEnv) {
			e.f.OnError("ListObjectsV2", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
		}, "GarbageCollectionFailed: AccessDenied: Access Denied"},
		{"tags unreadable", func(e *testEnv) {
			e.f.OnError("GetObjectTagging", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
		}, "GarbageCollectionFailed: S3GarbageCollectionFailed: AccessDenied: Access Denied"},
		{"no repository output", func(e *testEnv) {
			e.cfn.EditStack("CDKToolkit", func(s *awsfake.FakeStack) { s.Outputs = slices.Delete(slices.Clone(s.Outputs), 1, 2) })
		}, "GarbageCollectionFailed: MissingBootstrapStackOutput: The CDK toolkit stack (CDKToolkit) does not have an output named ImageRepositoryName. Use 'cdk bootstrap' to correct this."},
		{"images undescribable", func(e *testEnv) {
			e.f.OnError("DescribeImages", http.StatusBadRequest, `{"__type":"RepositoryNotFoundException","message":"gone"}`)
		}, "GarbageCollectionFailed: EcrGarbageCollectionFailed: RepositoryNotFoundException: gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.defaultObjects()
			e.defaultImages()
			tc.setup(e)
			err := e.collect(t, Options{Action: ActionTag, RollbackBufferDays: 1})
			if err == nil || jsString(err) != tc.want {
				t.Fatalf("error = %v, want %s", err, tc.want)
			}
			if _, ok := errors.AsType[smithy.APIError](err); ok {
				t.Error("the error keeps its cause")
			}
		})
	}
}

func TestStringified(t *testing.T) {
	cause := &smithy.GenericAPIError{Code: "AccessDenied", Message: "Access Denied"}
	// M.3-D5: mirrors upstream pending review: the cause becomes text.
	err := stringified(t.Context(), "S3GarbageCollectionFailed", "", cause)
	if err.Error() != "AccessDenied: Access Denied" || errors.Is(err, cause) || !errors.Is(err, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "S3GarbageCollectionFailed"}) {
		t.Errorf("stringified = %#v", err)
	}
	err = stringified(t.Context(), "GarbageCollectionFailed", "", err)
	if jsString(err) != "GarbageCollectionFailed: S3GarbageCollectionFailed: AccessDenied: Access Denied" {
		t.Errorf("stringified twice = %s", jsString(err))
	}
	if err := stringified(t.Context(), "StackRefreshFailed", "Error refreshing stacks: ", cause); err.Error() != "Error refreshing stacks: AccessDenied: Access Denied" {
		t.Errorf("stringified with a prefix = %v", err)
	}

	// A cancelled context's error keeps its cause, for the cancellation rules.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = stringified(ctx, "StackRefreshFailed", "Error refreshing stacks: ", context.Canceled)
	if !errors.Is(err, context.Canceled) || err.Error() != "Error refreshing stacks: context canceled" || !errors.Is(err, &cdkerr.Error{Code: "StackRefreshFailed"}) {
		t.Errorf("stringified when cancelled = %#v", err)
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

// A batch waits for a refresh when the last is more than 10 minutes old; a refresh that failed means none comes, and the wait times out 10 minutes later (M.3-D8, mirrored pending review).
func TestCollectWaitsForAStaleRefresh(t *testing.T) {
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
				if want := "GarbageCollectionFailed: " + tc.passCode + ": StackRefreshTimeout: refreshStacks took too long; the background thread likely threw an error"; err == nil || jsString(err) != want {
					t.Errorf("error = %v, want %s", err, want)
				}
				if elapsed := time.Since(epoch); elapsed != 21*time.Minute {
					t.Errorf("elapsed %v, want 21 minutes: 11 to read, 10 to wait", elapsed)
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
