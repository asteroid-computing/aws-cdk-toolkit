// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"context"
	"encoding/base64"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecr/types"
)

// repositoryURI returns the URI of the ECR repository name, or nothing when there is no such repository, as upstream's repositoryUri does.
func repositoryURI(ctx context.Context, client *ecr.Client, name string) (string, error) {
	out, err := client.DescribeRepositories(ctx, &ecr.DescribeRepositoriesInput{RepositoryNames: []string{name}})
	if errorCode(err) == "RepositoryNotFoundException" {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if len(out.Repositories) == 0 {
		return "", nil
	}
	return aws.ToString(out.Repositories[0].RepositoryUri), nil
}

// imageExists reports whether the ECR repository has an image tagged tag, as upstream's imageExists does: ImageNotFoundException means it hasn't, any answer means it has, and any other error is returned.
func imageExists(ctx context.Context, client *ecr.Client, repository, tag string) (bool, error) {
	_, err := client.DescribeImages(ctx, &ecr.DescribeImagesInput{RepositoryName: aws.String(repository), ImageIds: []types.ImageIdentifier{{ImageTag: aws.String(tag)}}})
	if errorCode(err) == "ImageNotFoundException" {
		return false, nil
	}
	return err == nil, err
}

// ecrLogin is a login to an ECR registry.
type ecrLogin struct {
	username, password string
	endpoint           string // the registry's proxy endpoint, such as https://111111111111.dkr.ecr.us-east-1.amazonaws.com
}

// ecrCredentials returns a login to the registry of client's account and region, from an authorization token, as upstream's obtainEcrCredentials does, sending a debug message with emit first.
// The token is decoded as the docker credential helper's fromECR decodes it (H.4): a user and a secret separated by a colon, anything after a second colon being dropped, with upstream's two errors.
func ecrCredentials(ctx context.Context, client *ecr.Client, emit emitter) (ecrLogin, error) {
	if err := emit(iohost.AssetEventDebug, "Fetching ECR authorization token"); err != nil {
		return ecrLogin{}, err
	}
	out, err := client.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return ecrLogin{}, err
	}
	if len(out.AuthorizationData) == 0 {
		return ecrLogin{}, textError("No authorization data received from ECR")
	}
	data := out.AuthorizationData[0]
	token, err := decodeToken(aws.ToString(data.AuthorizationToken))
	parts := strings.Split(string(token), ":")
	username, password := parts[0], ""
	if len(parts) > 1 {
		password = parts[1]
	}
	if err != nil || username == "" || password == "" {
		return ecrLogin{}, textError("unexpected ECR authData format")
	}
	return ecrLogin{username: username, password: password, endpoint: aws.ToString(data.ProxyEndpoint)}, nil
}

// decodeToken decodes an ECR authorization token from base64.
//
// H.3, a divergence the owner approved (#64): the decoding is strict, so a token that isn't valid base64 fails, where upstream's Buffer.from, Node's lenient decoding, decodes what it can of it.
// ECR's real tokens are always valid base64, so the two never decode one differently.
// It is the docker credential helper's decodeToken, so that the two decode alike.
func decodeToken(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(s)
}
