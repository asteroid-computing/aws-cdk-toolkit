// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/logging"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// The backoff tests port upstream's sdk-retry tests.

// scheduled is the delay before retry attempt before jitter, for a 1 s base and a 15 s cap.
func scheduled(attempt int) time.Duration {
	return min(time.Second<<attempt, 15*time.Second)
}

// topOfWindow returns the backoff with jitter pinned to the top of its window, which is the delay the schedule asks for.
func topOfWindow(base, cap time.Duration) cappedBackoff {
	return cappedBackoff{base: base, cap: cap, rand: func() float64 { return 1 }}
}

func delay(t *testing.T, b cappedBackoff, attempt int) time.Duration {
	t.Helper()
	d, err := b.BackoffDelay(attempt, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestBackoffGrows(t *testing.T) {
	b := topOfWindow(time.Second, 15*time.Second)
	for attempt, want := range map[int]time.Duration{1: 2 * time.Second, 2: 4 * time.Second, 3: 8 * time.Second} {
		if got := delay(t, b, attempt); got != want {
			t.Errorf("delay(%d) = %v, want %v", attempt, got, want)
		}
	}
}

func TestRetryQuota(t *testing.T) {
	// The JavaScript SDK's quota: 500 tokens, 5 for a retry after throttling and 10 after any other error.
	for _, tc := range []struct {
		name    string
		err     error
		retries int
	}{
		{"throttling", &smithy.GenericAPIError{Code: "Throttling"}, 100},
		{"a timeout", &smithy.GenericAPIError{Code: "RequestTimeout"}, 50},
		{"a 5xx", &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: http.StatusServiceUnavailable}}, Err: errors.New("service unavailable")}, 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRetryer("", 7, cappedBackoff{base: time.Second, cap: 15 * time.Second})
			for i := range tc.retries {
				if _, err := r.GetRetryToken(t.Context(), tc.err); err != nil {
					t.Fatalf("retry %d refused: %v", i+1, err)
				}
			}
			if _, err := r.GetRetryToken(t.Context(), tc.err); err == nil {
				t.Errorf("retry %d allowed, want the quota spent after %d", tc.retries+1, tc.retries)
			}
		})
	}
	t.Run("a retry that succeeds refunds its cost", func(t *testing.T) {
		r := newRetryer("", 7, cappedBackoff{base: time.Second, cap: 15 * time.Second})
		throttled := &smithy.GenericAPIError{Code: "Throttling"}
		for range 200 {
			release, err := r.GetRetryToken(t.Context(), throttled)
			if err != nil {
				t.Fatalf("retry refused: %v", err)
			}
			if err := release(nil); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestBackoffCapped(t *testing.T) {
	b := topOfWindow(time.Second, 15*time.Second)
	for _, attempt := range []int{4, 5, 10, 20} {
		if got := delay(t, b, attempt); got != 15*time.Second {
			t.Errorf("delay(%d) = %v, want 15s", attempt, got)
		}
	}
}

func TestBackoffAtLeastHalf(t *testing.T) {
	b := cappedBackoff{base: time.Second, cap: 15 * time.Second, rand: func() float64 { return 0 }}
	for attempt, want := range map[int]time.Duration{1: time.Second, 4: 7500 * time.Millisecond, 20: 7500 * time.Millisecond} {
		if got := delay(t, b, attempt); got != want {
			t.Errorf("delay(%d) = %v, want %v", attempt, got, want)
		}
	}
}

func TestBackoffWindow(t *testing.T) {
	b := cappedBackoff{base: time.Second, cap: 15 * time.Second}
	for attempt := 1; attempt <= 10; attempt++ {
		for range 100 {
			if d := delay(t, b, attempt); d < scheduled(attempt)/2 || d >= scheduled(attempt) {
				t.Fatalf("delay(%d) = %v, want in [%v, %v)", attempt, d, scheduled(attempt)/2, scheduled(attempt))
			}
		}
	}
}

func TestBackoffDisperses(t *testing.T) {
	b := cappedBackoff{base: time.Second, cap: 15 * time.Second}
	seen := map[time.Duration]bool{}
	for range 50 {
		seen[delay(t, b, 4)] = true
	}
	if len(seen) < 2 {
		t.Error("50 delays were all the same")
	}
}

func TestBackoffCloudFormationTotal(t *testing.T) {
	// Upstream's production configuration: 7 attempts, so 6 retries, from 1 s, capped at 15 s.
	b := topOfWindow(time.Second, 15*time.Second)
	var total time.Duration
	for attempt := 1; attempt <= 6; attempt++ {
		total += delay(t, b, attempt)
	}
	if total != 59*time.Second {
		t.Errorf("total = %v, want 59s (2+4+8+15+15+15)", total)
	}
}

func TestBackoffBase(t *testing.T) {
	b := topOfWindow(100*time.Millisecond, 10*time.Second)
	if got := delay(t, b, 1); got != 200*time.Millisecond {
		t.Errorf("delay(1) = %v, want 200ms", got)
	}
	if got := delay(t, b, 2); got != 400*time.Millisecond {
		t.Errorf("delay(2) = %v, want 400ms", got)
	}
}

func TestRetryers(t *testing.T) {
	cfg, _ := baseConfig(t, Options{Config: &aws.Config{Region: "eu-west-1"}})
	var cfnOpts cloudformation.Options
	CloudFormationOptions(&cfnOpts)
	var stsOpts sts.Options
	stsOptions(&stsOpts)
	throttled := errors.New("throttled")
	for _, tc := range []struct {
		name     string
		retryer  aws.Retryer
		attempts int
		min, max []time.Duration // the delay before retries 1, 2, ...
	}{
		{"default", cfg.Retryer(), 7, []time.Duration{300 * time.Millisecond, 600 * time.Millisecond, 7500 * time.Millisecond}, []time.Duration{600 * time.Millisecond, 1200 * time.Millisecond, 15 * time.Second}},
		{"CloudFormation", cfnOpts.Retryer, 7, []time.Duration{time.Second, 2 * time.Second, 7500 * time.Millisecond}, []time.Duration{2 * time.Second, 4 * time.Second, 15 * time.Second}},
		{"STS", stsOpts.Retryer, 3, []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}, []time.Duration{200 * time.Millisecond, 400 * time.Millisecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.retryer.MaxAttempts(); got != tc.attempts {
				t.Errorf("MaxAttempts() = %d, want %d", got, tc.attempts)
			}
			for i := range tc.min {
				attempt := i + 1
				if i == 2 && tc.attempts == 7 {
					attempt = 6 // well past the cap
				}
				for range 20 {
					d, err := tc.retryer.RetryDelay(attempt, throttled)
					if err != nil {
						t.Fatal(err)
					}
					if d < tc.min[i] || d >= tc.max[i] {
						t.Fatalf("RetryDelay(%d) = %v, want in [%v, %v)", attempt, d, tc.min[i], tc.max[i])
					}
				}
			}
		})
	}
}

func TestMaxAttemptsSettingIgnored(t *testing.T) {
	isolate(t, "[default]\nregion = eu-west-1\nmax_attempts = 2\n", "")
	t.Setenv("AWS_MAX_ATTEMPTS", "2")
	t.Setenv("AWS_RETRY_MODE", "adaptive")
	cfg, _ := baseConfig(t, Options{})
	if cfg.RetryMaxAttempts != 0 || cfg.RetryMode != "" || cfg.Retryer().MaxAttempts() != 7 {
		t.Errorf("RetryMaxAttempts = %d, RetryMode = %q, MaxAttempts() = %d, want 0, none and 7", cfg.RetryMaxAttempts, cfg.RetryMode, cfg.Retryer().MaxAttempts())
	}
}

// clientRetryers returns the retryers of the clients the toolkit makes from cfg, by service.
func clientRetryers(cfg aws.Config) map[string]aws.Retryer {
	return map[string]aws.Retryer{
		"SSM":            ssm.NewFromConfig(cfg).Options().Retryer,
		"CloudFormation": cloudformation.NewFromConfig(cfg, CloudFormationOptions).Options().Retryer,
		"STS":            sts.NewFromConfig(cfg, stsOptions).Options().Retryer,
	}
}

func TestRetrySettings(t *testing.T) {
	t.Run("the caller's attempts beat each client's own", func(t *testing.T) {
		cfg, _ := baseConfig(t, Options{Config: &aws.Config{Region: "eu-west-1", RetryMaxAttempts: 9}, Retry: Retry{MaxAttempts: 2}})
		for service, r := range clientRetryers(cfg) {
			if got := r.MaxAttempts(); got != 2 {
				t.Errorf("%s MaxAttempts() = %d, want 2", service, got)
			}
		}
	})
	t.Run("adaptive mode keeps each client's attempts and backoff", func(t *testing.T) {
		cfg, _ := baseConfig(t, Options{Config: &aws.Config{Region: "eu-west-1"}, Retry: Retry{Mode: aws.RetryModeAdaptive}})
		want := map[string]struct {
			attempts int
			base     time.Duration
		}{"SSM": {7, 300 * time.Millisecond}, "CloudFormation": {7, time.Second}, "STS": {3, 100 * time.Millisecond}}
		for service, r := range clientRetryers(cfg) {
			// The STS client wraps its retryer, to retry one more error.
			if _, ok := r.(*retry.AdaptiveMode); (!ok && service != "STS") || r.MaxAttempts() != want[service].attempts {
				t.Errorf("%s retryer = %T with %d attempts, want an adaptive one with %d", service, r, r.MaxAttempts(), want[service].attempts)
			}
			if d, err := r.RetryDelay(1, errors.New("throttled")); err != nil || d < want[service].base || d >= 2*want[service].base {
				t.Errorf("%s RetryDelay(1) = %v, %v, want in [%v, %v)", service, d, err, want[service].base, 2*want[service].base)
			}
		}
		o := sts.Options{RetryMode: aws.RetryModeAdaptive}
		stsOptions(&o)
		if _, ok := o.Retryer.(*retry.AdaptiveMode); !ok {
			t.Errorf("STS retryer = %T, want an adaptive one", o.Retryer)
		}
	})
	t.Run("every client gets its own retryer", func(t *testing.T) {
		cfg, _ := baseConfig(t, Options{Config: &aws.Config{Region: "eu-west-1"}, Retry: Retry{Mode: aws.RetryModeAdaptive}})
		first, second := clientRetryers(cfg), clientRetryers(cfg)
		for service := range first {
			if first[service] == second[service] {
				t.Errorf("two %s clients share a retryer", service)
			}
		}
	})
	t.Run("1 attempt disables retries", func(t *testing.T) {
		f := awsfake.New(t)
		fakeCfg := f.ConfigFor("us-east-1")
		cfg, _ := baseConfig(t, Options{Config: &fakeCfg, Retry: Retry{MaxAttempts: 1}})
		f.OnError("GetParameter", http.StatusBadRequest, `{"__type":"ThrottlingException","message":"Rate exceeded"}`)
		if _, err := ssm.NewFromConfig(cfg).GetParameter(t.Context(), &ssm.GetParameterInput{Name: aws.String("foo")}); err == nil {
			t.Fatal("GetParameter succeeded")
		}
		if n := len(f.CallsTo("GetParameter")); n != 1 {
			t.Errorf("GetParameter was tried %d times, want once", n)
		}
	})
}

func TestRetryValidate(t *testing.T) {
	for _, r := range []Retry{{}, {MaxAttempts: 1}, {MaxAttempts: 10, Mode: aws.RetryModeStandard}, {Mode: aws.RetryModeAdaptive}} {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v, want no error", r, err)
		}
	}
	for _, tc := range []struct {
		r    Retry
		want string
	}{
		{Retry{MaxAttempts: -1}, "invalid value provided for max attempts: '-1', must be a whole number of at least 1"},
		{Retry{Mode: "adaptve"}, "invalid value provided for retry mode: 'adaptve', must be one of 'standard' or 'adaptive'"},
		{Retry{Mode: "legacy"}, "invalid value provided for retry mode: 'legacy', must be one of 'standard' or 'adaptive'"},
	} {
		err, ok := errors.AsType[*cdkerr.Error](tc.r.Validate())
		if !ok || err.Kind != cdkerr.KindToolkit || err.Code != "InvalidRetryConfiguration" || err.Msg != tc.want {
			t.Errorf("%+v: error = %v, want InvalidRetryConfiguration with %q", tc.r, err, tc.want)
		}
	}
}

// The tests of upstream's middleware.test.ts.
func TestThrottlingErrorNamesTheCall(t *testing.T) {
	get := func(t *testing.T, status int, body string) (rec *toolkittest.Recorder, err error) {
		t.Helper()
		client, f, rec := fakeSSM(t)
		f.OnError("GetParameter", status, body)
		synctest.Test(t, func(t *testing.T) {
			_, err = client.GetParameter(t.Context(), &ssm.GetParameterInput{Name: aws.String("foo")})
		})
		return rec, err
	}
	t.Run("names the API call in a throttling error, with the attempts of all retries", func(t *testing.T) {
		rec, err := get(t, http.StatusBadRequest, `{"__type":"ThrottlingException","message":"Rate exceeded"}`)
		apiErr, ok := errors.AsType[smithy.APIError](err)
		if !ok || apiErr.ErrorCode() != "ThrottlingException" || !regexp.MustCompile(`^Rate exceeded \(SSM\.GetParameter, 7 attempts, \d+ms retry\)$`).MatchString(apiErr.ErrorMessage()) {
			t.Fatalf("error = %v, want one whose message names the call", err)
		}
		if _, ok := errors.AsType[*retry.MaxAttemptsError](err); !ok {
			t.Errorf("error = %v, want the SDK's errors kept", err)
		}
		if strings.Count(err.Error(), "GetParameter") != 1 {
			t.Errorf("error = %q, want the SDK's text, which names the call once", err)
		}
		if got := strings.Join(traces(t, rec), "\n"); !strings.Contains(got, apiErr.ErrorMessage()) {
			t.Errorf("traces = %q, want the message", got)
		}
	})
	t.Run("leaves other errors unchanged", func(t *testing.T) {
		_, err := get(t, http.StatusBadRequest, `{"__type":"ValidationException","message":"No updates are to be performed."}`)
		if apiErr, ok := errors.AsType[smithy.APIError](err); !ok || apiErr.ErrorMessage() != "No updates are to be performed." {
			t.Errorf("error = %v, want its message unchanged", err)
		}
	})
	t.Run("leaves throttling errors from resolving credentials unchanged", func(t *testing.T) {
		f := awsfake.New(t)
		fakeCfg := f.ConfigFor("us-east-1")
		throttled := &smithy.OperationError{ServiceID: "STS", OperationName: "AssumeRole", Err: &smithy.GenericAPIError{Code: "Throttling", Message: "Rate exceeded"}}
		fakeCfg.Credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return aws.Credentials{}, throttled })
		cfg, _ := baseConfig(t, Options{Config: &fakeCfg})
		synctest.Test(t, func(t *testing.T) {
			_, err := ssm.NewFromConfig(cfg).GetParameter(t.Context(), &ssm.GetParameterInput{Name: aws.String("foo")})
			if apiErr, ok := errors.AsType[smithy.APIError](err); !ok || apiErr.ErrorMessage() != "Rate exceeded" {
				t.Errorf("error = %v, want the credentials' message unchanged", err)
			}
		})
	})
}

// fakeSSM returns an SSM client that talks to the fake through the toolkit's client settings, and the recorder of the traces it sends.
func fakeSSM(t *testing.T) (*ssm.Client, *awsfake.Server, *toolkittest.Recorder) {
	t.Helper()
	f := awsfake.New(t)
	fakeCfg := f.ConfigFor("us-east-1")
	cfg, rec := baseConfig(t, Options{Config: &fakeCfg})
	return ssm.NewFromConfig(cfg), f, rec
}

// traces returns the texts of the CDK_SDK_I0100 messages rec received, checking their level and payload.
func traces(t *testing.T, rec *toolkittest.Recorder) []string {
	t.Helper()
	var out []string
	for _, m := range rec.WithCode("CDK_SDK_I0100") {
		p, ok := m.Data.(iohost.SDKTrace)
		if m.Level != iohost.LevelTrace || !ok || m.Text != "[SDK "+p.SDKLevel+"] "+p.Content {
			t.Errorf("message = %+v, want a trace with an SDKTrace payload that matches its text", m)
		}
		out = append(out, m.Text)
	}
	return out
}

func TestCallTrace(t *testing.T) {
	client, f, rec := fakeSSM(t)
	f.On("GetParameter", `{"Parameter":{"Name":"foo","Value":"bar"}}`)
	if _, err := client.GetParameter(t.Context(), &ssm.GetParameterInput{Name: aws.String("foo")}); err != nil {
		t.Fatal(err)
	}
	if got, want := traces(t, rec), []string{"[SDK info] SSM.GetParameter -> OK"}; !slices.Equal(got, want) {
		t.Errorf("traces = %q, want %q", got, want)
	}
}

func TestCallTraceError(t *testing.T) {
	client, f, rec := fakeSSM(t)
	f.OnError("GetParameter", http.StatusBadRequest, `{"__type":"ParameterNotFound","message":"Parameter foo not found."}`)
	if _, err := client.GetParameter(t.Context(), &ssm.GetParameterInput{Name: aws.String("foo")}); err == nil {
		t.Fatal("GetParameter succeeded")
	}
	if got, want := traces(t, rec), []string{"[SDK error] SSM.GetParameter -> ParameterNotFound: Parameter foo not found."}; !slices.Equal(got, want) {
		t.Errorf("traces = %q, want %q", got, want)
	}
}

func TestCallTraceRetried(t *testing.T) {
	client, f, rec := fakeSSM(t)
	f.OnError("GetParameter", http.StatusBadRequest, `{"__type":"ThrottlingException","message":"Rate exceeded"}`)
	f.Then("GetParameter", http.StatusOK, `{"Parameter":{"Name":"foo","Value":"bar"}}`)
	if _, err := client.GetParameter(t.Context(), &ssm.GetParameterInput{Name: aws.String("foo")}); err != nil {
		t.Fatal(err)
	}
	got := traces(t, rec)
	m := regexp.MustCompile(`^\[SDK info\] \[2 attempts, (\d+)ms retry\] SSM\.GetParameter -> OK$`).FindStringSubmatch(strings.Join(got, "\n"))
	if m == nil {
		t.Fatalf("traces = %q, want one line for two attempts", got)
	}
	// The first retry waits between 300 and 600 ms.
	if ms, _ := strconv.Atoi(m[1]); ms < 300 || ms > 1500 {
		t.Errorf("retry wait = %d ms, want at least 300 ms", ms)
	}
}

func TestCallTraceOmitsInput(t *testing.T) {
	client, f, rec := fakeSSM(t)
	f.On("PutParameter", `{"Version":1}`)
	if _, err := client.PutParameter(t.Context(), &ssm.PutParameterInput{Name: aws.String("db-password"), Value: aws.String("hunter2"), Type: "SecureString"}); err != nil {
		t.Fatal(err)
	}
	got := traces(t, rec)
	if len(got) != 1 {
		t.Fatalf("traces = %q, want one", got)
	}
	for _, s := range []string{"hunter2", "db-password"} {
		if strings.Contains(got[0], s) {
			t.Errorf("trace %q holds the input %q", got[0], s)
		}
	}
}

func TestUserAgent(t *testing.T) {
	client, f, _ := fakeSSM(t)
	f.On("GetParameter", `{"Parameter":{"Name":"foo","Value":"bar"}}`)
	if _, err := client.GetParameter(t.Context(), &ssm.GetParameterInput{Name: aws.String("foo")}); err != nil {
		t.Fatal(err)
	}
	ua := f.CallsTo("GetParameter")[0].Header.Get("User-Agent")
	if !regexp.MustCompile(`(^| )asteroid-computing-aws-cdk-toolkit/\S+`).MatchString(ua) {
		t.Errorf("User-Agent = %q, want it to name asteroid-computing-aws-cdk-toolkit", ua)
	}
}

func TestCallerConfigUntouched(t *testing.T) {
	apiOptions := make([]func(*middleware.Stack) error, 0, 4)
	caller := aws.Config{Region: "eu-west-1", APIOptions: apiOptions}
	baseConfig(t, Options{Config: &caller})
	if len(caller.APIOptions) != 0 || caller.Retryer != nil || caller.Logger != nil {
		t.Errorf("the caller's configuration changed: %+v", caller)
	}
}

func TestSDKLogger(t *testing.T) {
	cfg, rec := baseConfig(t, Options{Config: &aws.Config{Region: "eu-west-1"}})
	cfg.Logger.Logf(logging.Debug, "too much detail")
	cfg.Logger.(logging.ContextLogger).WithContext(t.Context()).Logf(logging.Warn, "response has no %s", "checksum")
	if got, want := traces(t, rec), []string{"[SDK warn] response has no checksum"}; !slices.Equal(got, want) {
		t.Errorf("traces = %q, want %q", got, want)
	}
}

// TestCallMessage ports upstream's sdk-logger formatting tests, without the input upstream's line holds.
func TestCallMessage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attempts int
		err      error
		want     string
	}{
		{"success", 1, nil, "[SDK info] S3.GetBucketLocation -> OK"},
		{"success after retries", 2, nil, "[SDK info] [2 attempts, 30ms retry] S3.GetBucketLocation -> OK"},
		{"failure", 1, errors.New("it failed"), "[SDK error] S3.GetBucketLocation -> it failed"},
		{"failure after retries", 2, errors.New("it failed"), "[SDK error] [2 attempts, 30ms retry] S3.GetBucketLocation -> it failed"},
		{"service ID with spaces", 1, nil, "[SDK info] Route53.GetHostedZone -> OK"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, op := "S3", "GetBucketLocation"
			if tc.name == "service ID with spaces" {
				service, op = "Route 53", "GetHostedZone"
			}
			m := callMessage(callName(service, op), tc.attempts, 30*time.Millisecond, tc.err)
			if m.Text != tc.want || m.Code != "CDK_SDK_I0100" || m.Level != iohost.LevelTrace {
				t.Errorf("message = %+v, want a trace %q", m, tc.want)
			}
		})
	}
}
