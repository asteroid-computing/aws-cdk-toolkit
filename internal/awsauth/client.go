// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/buildinfo"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/logging"
	"github.com/aws/smithy-go/middleware"
)

// userAgentName is the name the toolkit's AWS calls carry in their user agent, followed by this module's version (Epic D's D.3-D2).
const userAgentName = "asteroid-computing-aws-cdk-toolkit"

// configure applies the toolkit's client settings to cfg, as upstream's SDK class does to every client it makes: retries, the user agent, a trace of each call, and the SDK's warnings.
func configure(cfg *aws.Config, io *iohelper.Helper, r Retry) {
	cfg.Retryer = func() aws.Retryer {
		return newRetryer(r.Mode, 7, cappedBackoff{base: 300 * time.Millisecond, cap: 15 * time.Second})
	}
	// The SDK gives both to every client's options, and wraps a client's retryer when the attempts aren't 0, so they beat the attempts of the client's own.
	// They also replace AWS_MAX_ATTEMPTS, AWS_RETRY_MODE and their profile settings, which upstream's library doesn't read.
	cfg.RetryMaxAttempts = r.MaxAttempts
	cfg.RetryMode = r.Mode
	cfg.APIOptions = append(slices.Clip(cfg.APIOptions), awsmiddleware.AddUserAgentKeyValue(userAgentName, buildinfo.Version()), callTrace(io))
	cfg.Logger = sdkLogger{ctx: context.Background(), io: io}
}

// CloudFormationOptions sets a CloudFormation client's retries, which wait longer than other clients' do, as upstream's do.
// Callers pass it to cloudformation.NewFromConfig.
func CloudFormationOptions(o *cloudformation.Options) {
	o.Retryer = newRetryer(o.RetryMode, 7, cappedBackoff{base: time.Second, cap: 15 * time.Second})
}

// Retry are the caller's retry settings for every client but the one that assumes roles: upstream's SdkRetrySettings.
type Retry struct {
	// MaxAttempts is the number of attempts a call gets, the first included; 0 means each client's own.
	MaxAttempts int

	// Mode is standard or adaptive, which also slows a client's calls down once some are throttled; empty means standard.
	Mode aws.RetryMode
}

// Validate fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] and Code "InvalidRetryConfiguration" when a setting has a value that isn't allowed.
func (r Retry) Validate() error {
	if r.MaxAttempts < 0 {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidRetryConfiguration", Msg: fmt.Sprintf("invalid value provided for max attempts: '%d', must be a whole number of at least 1", r.MaxAttempts)}
	}
	switch r.Mode {
	case "", aws.RetryModeStandard, aws.RetryModeAdaptive:
		return nil
	}
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidRetryConfiguration", Msg: fmt.Sprintf("invalid value provided for retry mode: '%s', must be one of 'standard' or 'adaptive'", r.Mode)}
}

// ForcePathStyleEnv names the environment variable that makes S3 clients use path-style addressing, for an S3 emulator, such as LocalStack or MinIO, reached by a host name: upstream's CDK_S3_FORCE_PATH_STYLE.
// It is one of the process globals the library reads (H.2-D7).
const ForcePathStyleEnv = "CDK_S3_FORCE_PATH_STYLE"

// S3Options sets an S3 client's addressing as upstream's forceS3PathStyle does: path style when [ForcePathStyleEnv] is set to anything, or when the S3 endpoint the environment names is a loopback host, for the emulators that serve only path-style URLs (H.2-D7).
// Otherwise it leaves the SDK's choice, which is path style for an IP address endpoint already.
// Callers pass it to s3.NewFromConfig.
func S3Options(o *s3.Options) {
	if os.Getenv(ForcePathStyleEnv) != "" || isLoopback(s3EndpointFromEnv()) {
		o.UsePathStyle = true
	}
}

// s3EndpointFromEnv returns the S3 endpoint the environment names: AWS_ENDPOINT_URL_S3 when it is set, even to nothing, or else AWS_ENDPOINT_URL, as upstream's ?? picks between them.
//
// H.2-D7: mirrors upstream pending review: the endpoint is read from the two variables, as upstream reads them; the recommendation tests the client's resolved BaseEndpoint instead, which also covers a profile's endpoint_url.
func s3EndpointFromEnv() string {
	if e, ok := os.LookupEnv("AWS_ENDPOINT_URL_S3"); ok {
		return e
	}
	return os.Getenv("AWS_ENDPOINT_URL")
}

// isLoopback reports whether endpoint is a URL whose host is localhost, 127.* or ::1, as upstream's isLoopbackEndpoint does.
func isLoopback(endpoint string) bool {
	if endpoint == "" {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "localhost" || strings.HasPrefix(host, "127.") || host == "::1"
}

// stsOptions sets the retries of an STS client that checks credentials or finds the default account: three quick attempts, as upstream makes them.
func stsOptions(o *sts.Options) {
	o.Retryer = newRetryer(o.RetryMode, 3, cappedBackoff{base: 100 * time.Millisecond, cap: 15 * time.Second})
}

// The retry quota's costs in the JavaScript SDK upstream uses, @smithy/util-retry's StandardRetryStrategy (from @smithy/core), without its opt-in SMITHY_NEW_RETRIES_2026: a retry after a throttling error costs 5, and one after any other error it retries, a transient one such as a timeout, a connection error or a 5xx status, costs 10.
// The Go SDK has, since v1.48.0, the same two classes, throttling and the rest, but costs them 5 and 14, so both are set.
const (
	jsRetryCost           = 10
	jsThrottlingRetryCost = 5
)

// newRetryer returns the SDK's standard retryer, or its adaptive one when mode is adaptive, with attempts and backoff in place of its own, and the JavaScript SDK's retry quota: upstream's sdkRetryStrategy.
// Each client has its own, since a retryer holds the client's quota, and in adaptive mode its rate limiter, and throttling by one service mustn't slow the calls to another.
//
// The rest of the quota is the JavaScript SDK's already: 500 tokens, a first attempt that succeeds adds 1, and a retry that succeeds refunds its cost.
// So is the x-amz-retry-after header, which moves the wait into the window from the backoff's delay to 5 s beyond it.
// Two differences remain: the JavaScript SDK also reads a Retry-After header, which the Go SDK ignores, and the Go SDK backs a long-polling operation off when the quota is spent, which the JavaScript SDK does only with SMITHY_NEW_RETRIES_2026; no operation the toolkit calls is long-polling.
func newRetryer(mode aws.RetryMode, attempts int, backoff retry.BackoffDelayer) aws.Retryer {
	opts := []func(*retry.StandardOptions){jsQuota, func(o *retry.StandardOptions) {
		o.MaxAttempts = attempts
		o.Backoff = backoff
	}}
	if mode == aws.RetryModeAdaptive {
		return retry.NewAdaptiveMode(func(o *retry.AdaptiveModeOptions) { o.StandardOptions = opts })
	}
	return retry.NewStandard(opts...)
}

// jsQuota gives a standard retryer the JavaScript SDK's retry quota, as [newRetryer] describes.
func jsQuota(o *retry.StandardOptions) {
	o.RetryCost = jsRetryCost
	o.ThrottlingRetryCost = jsThrottlingRetryCost
}

// cappedBackoff is upstream's cappedExponentialBackoff.
// The delay before retry n is base·2ⁿ, capped, with equal jitter: a random point in its upper half, so that callers throttled together disperse and no wait collapses to nothing.
//
// The SDK numbers the first retry 1, the number of the attempt that failed, as the JavaScript SDK's ConfiguredRetryStrategy does.
type cappedBackoff struct {
	base, cap time.Duration

	// rand returns a number in [0, 1); nil means math/rand/v2's.
	rand func() float64
}

func (b cappedBackoff) BackoffDelay(attempt int, _ error) (time.Duration, error) {
	r := rand.Float64
	if b.rand != nil {
		r = b.rand
	}
	ms := min(float64(b.base.Milliseconds())*math.Exp2(float64(attempt)), float64(b.cap.Milliseconds()))
	return time.Duration(math.Floor(ms/2+r()*ms/2)) * time.Millisecond, nil
}

// callTrace returns the middleware that sends a CDK_SDK_I0100 trace for each API call: "Service.Op -> OK", or the error, preceded by the attempts and the time spent waiting between them when the call was retried.
// It also makes a throttled call's error name the call, as [nameThrottled] does.
//
// Upstream's line also holds the call's input, after the JavaScript SDK redacts the fields its models mark as sensitive.
// The Go SDK has no such redaction, so the input is left out (Epic D's D.3-D1).
func callTrace(io *iohelper.Helper) func(*middleware.Stack) error {
	return func(stack *middleware.Stack) error {
		// First in the finalize step, outside the retry loop, it sees the call as a whole.
		err := stack.Finalize.Add(middleware.FinalizeMiddlewareFunc("CDKCallTrace", func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
			var c call
			out, md, err := next.HandleFinalize(context.WithValue(ctx, callKey{}, &c), in)
			attempts := 1
			if r, ok := retry.GetAttemptResults(md); ok && len(r.Results) > 0 {
				attempts = len(r.Results)
			}
			name := callName(awsmiddleware.GetServiceID(ctx), awsmiddleware.GetOperationName(ctx))
			err = nameThrottled(err, name, attempts, c.waited)
			// A trace that can't be sent doesn't fail the call, as upstream doesn't wait for it.
			_ = io.Notify(ctx, callMessage(name, attempts, c.waited, err))
			return out, md, err
		}), middleware.Before)
		if err != nil {
			return err
		}
		// Last in the finalize step, inside the retry loop, it sees each attempt; the gaps between attempts are the time spent waiting to retry.
		return stack.Finalize.Add(middleware.FinalizeMiddlewareFunc("CDKCallTraceAttempt", func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
			c, _ := ctx.Value(callKey{}).(*call)
			if c != nil && !c.ended.IsZero() {
				c.waited += time.Since(c.ended)
			}
			out, md, err := next.HandleFinalize(ctx, in)
			if c != nil {
				c.ended = time.Now()
			}
			return out, md, err
		}), middleware.After)
	}
}

type callKey struct{}

// call is what callTrace learns about one API call's attempts.
type call struct {
	ended  time.Time     // when the last attempt ended
	waited time.Duration // the time between attempts
}

// callName returns the name of an API call, such as "CloudFormation.DescribeStacks": upstream's formatApiName.
// The service is the SDK's service ID without spaces, such as "Route53", which is the JavaScript client's name, as upstream prints it, for most services.
func callName(service, op string) string {
	return strings.ReplaceAll(service, " ", "") + "." + op
}

// formatAttempts returns how many attempts a call took, and how long it waited between them.
func formatAttempts(attempts int, waited time.Duration) string {
	return fmt.Sprintf("%d attempts, %dms retry", attempts, waited.Milliseconds())
}

// nameThrottled returns err, the error of the call name, with a throttling error's message, such as "Rate exceeded", naming the call that was throttled: upstream's throttlingErrorContextMiddleware.
// Every other error is returned as it is, since some callers compare messages, and so is one from another call, such as the AssumeRole call that gets this one's credentials, which names itself.
func nameThrottled(err error, name string, attempts int, waited time.Duration) error {
	if _, nested := errors.AsType[*smithy.OperationError](err); nested || retry.IsErrorThrottles(retry.DefaultThrottles).IsErrorThrottle(err) != aws.TrueTernary {
		return err
	}
	apiErr, ok := errors.AsType[smithy.APIError](err)
	if !ok {
		return err
	}
	return &throttledError{APIError: apiErr, err: err, call: name + ", " + formatAttempts(attempts, waited)}
}

// throttledError is a throttling error whose message names the call.
// Its Error method gives the SDK's text, which the client's error, that wraps it, starts with the call already.
type throttledError struct {
	smithy.APIError
	err  error
	call string
}

func (e *throttledError) Error() string { return e.err.Error() }
func (e *throttledError) Unwrap() error { return e.err }
func (e *throttledError) ErrorMessage() string {
	return e.APIError.ErrorMessage() + " (" + e.call + ")"
}

// callMessage returns the trace of the API call name.
func callMessage(name string, attempts int, waited time.Duration, err error) iohost.Message {
	level, result := "info", "OK"
	if err != nil {
		level, result = "error", describe(err)
	}
	var b strings.Builder
	if attempts > 1 {
		fmt.Fprintf(&b, "[%s] ", formatAttempts(attempts, waited))
	}
	fmt.Fprintf(&b, "%s -> %s", name, result)
	return sdkMessage(level, b.String())
}

// describe returns an API call's error as the JavaScript SDK's errors print, "Code: message", when it is an AWS error, and as Go prints it otherwise.
func describe(err error) string {
	apiErr, ok := errors.AsType[smithy.APIError](err)
	if !ok {
		return err.Error()
	}
	if apiErr.ErrorMessage() == "" {
		return apiErr.ErrorCode()
	}
	return apiErr.ErrorCode() + ": " + apiErr.ErrorMessage()
}

// sdkMessage returns a CDK_SDK_I0100 trace of content, which the SDK reported at level, as upstream's IoHostSdkLogger formats it.
func sdkMessage(level, content string) iohost.Message {
	return iohost.SDKI0100.Msg(fmt.Sprintf("[SDK %s] %s", level, content), iohost.SDKTrace{SDKLevel: level, Content: content})
}

// sdkLogger sends the SDK's warnings to the host as CDK_SDK_I0100 traces, synchronously, so they arrive in order (Epic D's ED-4).
// The SDK's debug output is dropped, as upstream judges it too much detail.
type sdkLogger struct {
	ctx context.Context
	io  *iohelper.Helper
}

func (l sdkLogger) Logf(c logging.Classification, format string, v ...any) {
	if c != logging.Warn {
		return
	}
	_ = l.io.Notify(l.ctx, sdkMessage("warn", fmt.Sprintf(format, v...)))
}

// WithContext returns the logger for one operation, whose messages carry its context.
func (l sdkLogger) WithContext(ctx context.Context) logging.Logger {
	l.ctx = ctx
	return l
}
