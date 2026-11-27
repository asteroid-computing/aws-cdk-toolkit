// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// versionIntroducingGetParameter is the bootstrap version that granted ssm:GetParameter, below which reading the version parameter may be denied.
const versionIntroducingGetParameter = 5

// RollbackVersion is the bootstrap version that rolling back a stack needs: upstream's BOOTSTRAP_STACK_VERSION_FOR_ROLLBACK.
const RollbackVersion = 23

// ValidateVersion checks that the environment's bootstrap version is at least expected, or does nothing when expected is nil: upstream's validateVersion.
//
// It reads the version from the named SSM parameter, or, when parameter is empty, from the toolkit stack's BootstrapVersion output.
// When reading the parameter is denied, it uses the output instead, with a warning, if that is below 5, the version that granted ssm:GetParameter; otherwise it fails with Code "BootstrapVersionSsmConfirmationFailed".
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindBootstrap] and Code "OutdatedBootstrapStack", whose Environment is this one, when the version is too old; and with the errors of [Environment.VersionFromSSMParameter] and [ToolkitInfo].
func (e *Environment) ValidateVersion(ctx context.Context, expected *int, parameter string) error {
	if expected == nil {
		return nil
	}
	if parameter != "" {
		v, err := e.VersionFromSSMParameter(ctx, parameter)
		if err == nil {
			return e.checkVersion(*expected, v, true)
		}
		if !isAccessDenied(err) {
			return err
		}
		info, terr := e.Toolkit(ctx)
		if terr != nil {
			return terr
		}
		if info.Found() {
			// A BootstrapVersion output that isn't a number is NaN to upstream, which is never below 5.
			if old, ok, _ := info.version(); ok && old < versionIntroducingGetParameter {
				if err := e.io.Warnf(ctx, "Could not read SSM parameter %s: %s, falling back to version from %s", parameter, errorMessage(err), info.StackName); err != nil {
					return err
				}
				return e.checkVersion(*expected, old, true)
			}
		}
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "BootstrapVersionSsmConfirmationFailed", Msg: fmt.Sprintf("This CDK deployment requires bootstrap stack version '%d', but during the confirmation via SSM parameter %s the following error occurred: %s", *expected, parameter, errorString(err)), Err: err}
	}
	info, err := e.Toolkit(ctx)
	if err != nil {
		return err
	}
	v, ok, err := info.version()
	if err != nil {
		return err
	}
	return e.checkVersion(*expected, v, ok)
}

// checkVersion records version, then fails when it is below expected; a version that isn't a number (ok false) passes, as NaN passes upstream's comparison.
// It records first, as upstream does, so that an outdated environment is recorded too.
func (e *Environment) checkVersion(expected, version int, ok bool) error {
	if e.record != nil {
		e.record(e.env, version, ok)
	}
	if ok && expected > version {
		return &cdkerr.Error{
			Kind:        cdkerr.KindBootstrap,
			Code:        "OutdatedBootstrapStack",
			Msg:         fmt.Sprintf("This CDK deployment requires bootstrap stack version '%d', found '%d' in %s. Please run 'cdk bootstrap'.", expected, version, e.env.Name),
			Environment: &cdkerr.Environment{Account: e.env.Account, Region: e.env.Region},
		}
	}
	return nil
}

// ValidateStackVersion is [Environment.ValidateVersion] for a stack: upstream's Deployments.validateBootstrapStackVersion.
// A failure is a [cdkerr.Error] of Code "BootstrapVersionValidation" whose message starts with the stack's name, and whose cause is ValidateVersion's error, which carries the environment when it is a bootstrap error.
//
// Rolling back a stack checks [RollbackVersion] with it.
func (e *Environment) ValidateStackVersion(ctx context.Context, stackName string, expected *int, parameter string) error {
	if err := e.ValidateVersion(ctx, expected, parameter); err != nil {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "BootstrapVersionValidation", Msg: stackName + ": " + errorMessage(err), Err: err}
	}
	return nil
}

// VersionFromSSMParameter reads the bootstrap version in the named SSM parameter, as parseInt reads it, once per environment in the registry.
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindBootstrap] and Code "SsmParameterNotFound", whose Environment is this one, when there is no such parameter, and with Code "SsmParameterNotANumber" when its value isn't a number.
func (e *Environment) VersionFromSSMParameter(ctx context.Context, parameter string) (int, error) {
	e.cache.ssmMu.Lock()
	defer e.cache.ssmMu.Unlock()
	if v, ok := e.cache.ssm[parameter]; ok {
		return v, nil
	}
	// A custom template may store the version as a SecureString; the flag is ignored for other parameters.
	out, err := e.ssm.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String(parameter), WithDecryption: aws.Bool(true)})
	if err != nil {
		if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "ParameterNotFound" {
			return 0, &cdkerr.Error{
				Kind:        cdkerr.KindBootstrap,
				Code:        "SsmParameterNotFound",
				Msg:         fmt.Sprintf("SSM parameter %s not found in %s. Has the environment been bootstrapped? Please run 'cdk bootstrap' (see https://docs.aws.amazon.com/cdk/latest/guide/bootstrapping.html)", parameter, e.env.Name),
				Err:         err,
				Environment: &cdkerr.Environment{Account: e.env.Account, Region: e.env.Region},
			}
		}
		return 0, err
	}
	value := "undefined" // what JavaScript makes of a parameter without a value
	if out.Parameter != nil && out.Parameter.Value != nil {
		value = *out.Parameter.Value
	}
	v, ok := parseInt(value)
	if !ok {
		return 0, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "SsmParameterNotANumber", Msg: fmt.Sprintf("SSM parameter %s not a number: %s", parameter, value)}
	}
	e.cache.ssm[parameter] = v
	return v, nil
}

// isAccessDenied reports whether err is AWS denying access, as upstream's isAccessDeniedError judges it.
func isAccessDenied(err error) bool {
	apiErr, ok := errors.AsType[smithy.APIError](err)
	return ok && (apiErr.ErrorCode() == "AccessDenied" || apiErr.ErrorCode() == "AccessDeniedException")
}

// errorMessage returns err's message, as upstream's formatErrorMessage does: an AWS error's message without its code, and a toolkit error's message followed by its cause's.
func errorMessage(err error) string {
	if e, ok := err.(*cdkerr.Error); ok && e.Err != nil {
		return e.Msg + "\n" + errorMessage(e.Err)
	} else if ok {
		return e.Msg
	}
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		return apiErr.ErrorMessage()
	}
	return err.Error()
}

// errorString returns err as JavaScript's template literals write an error: its name, a colon and its message.
func errorString(err error) string {
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		return apiErr.ErrorCode() + ": " + apiErr.ErrorMessage()
	}
	return err.Error()
}

// parseInt reads s as JavaScript's parseInt(s, 10) does, and reports false where parseInt gives NaN: leading white space and a sign are allowed, and the digits end at the first character that isn't one (E.1-D2).
// A number too large for an int saturates; no bootstrap version comes near.
func parseInt(s string) (int, bool) {
	s = strings.TrimLeftFunc(s, isJSWhiteSpace)
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	n, digits := 0, 0
	for ; digits < len(s) && s[digits] >= '0' && s[digits] <= '9'; digits++ {
		if n <= (math.MaxInt-9)/10 {
			n = n*10 + int(s[digits]-'0')
		} else {
			n = math.MaxInt
		}
	}
	if digits == 0 {
		return 0, false
	}
	if neg {
		n = -n
	}
	return n, true
}

// isJSWhiteSpace reports whether r is white space or a line terminator to JavaScript, which parseInt skips.
func isJSWhiteSpace(r rune) bool {
	return r == '\ufeff' || unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\n\v\f\r\u2028\u2029", r)
}
