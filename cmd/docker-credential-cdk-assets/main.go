// Command docker-credential-cdk-assets is a docker credential helper that reads registry logins from Secrets Manager or ECR, as listed in a CDK Docker credentials file.
// It is a Go port of the helper of the same name that upstream's cdk-assets npm package ships, and either one serves the other's builds: the name, the protocol and the file are the same.
//
// Install it with:
//
//	go install github.com/asteroid-computing/aws-cdk-toolkit/cmd/docker-credential-cdk-assets@latest
//
// Docker runs it for each registry a docker config file maps to it under credHelpers, as {"credHelpers": {"<registry>": "cdk-assets"}}, so it must be on the PATH docker runs with.
//
// # Commands
//
// It answers docker's get command: it reads a registry's address from stdin and writes its login to stdout as {"Username": …, "Secret": …}, and nothing else.
// Any other command, such as store, erase or list, does nothing and succeeds.
// On an error, it writes the error to stderr and exits with status 1.
//
// # The credentials file
//
// The file is $CDK_DOCKER_CREDS_FILE, or ~/.cdk/cdk-docker-creds.json, where the home directory is the user's from the user database, as the CDK CLI's helper reads it, or $HOME when the user isn't in it:
//
//	{
//	  "version": "1.0",
//	  "domainCredentials": {
//	    "registry.example.com": {
//	      "secretsManagerSecretId": "my-registry-login",
//	      "secretsUsernameField": "username",
//	      "secretsPasswordField": "secret",
//	      "assumeRoleArn": "arn:aws:iam::123456789012:role/my-role"
//	    },
//	    "123456789012.dkr.ecr.eu-west-2.amazonaws.com": {
//	      "ecrRepository": true,
//	      "assumeRoleArn": "arn:aws:iam::123456789012:role/my-role"
//	    }
//	  }
//	}
//
// Each key of domainCredentials is a registry: the hostname of the address docker passes, or else the address itself, with https:// added if it has no scheme.
// Its source is one of:
//
//   - secretsManagerSecretId, a secret's name or ARN: the secret string is a JSON object whose secretsUsernameField (by default username) and secretsPasswordField (by default secret) hold the login.
//   - ecrRepository, true: the login is an ECR authorization token for the default registry of the account whose credentials the helper has, in the default region.
//
// With assumeRoleArn, the helper assumes that role first, with the session name cdk-assets-<user>, and fetches the login with its credentials.
// The key is assumeRoleArn, as upstream's code reads it; upstream's README calls it roleArn, which neither helper reads.
// The version is read by neither helper.
//
// # AWS credentials
//
// The helper's AWS credentials and region are those the AWS SDK's default resolution finds in its own environment, which docker passes on from its own.
// Its calls carry cdk-assets in their user agent, as upstream's do.
// A profile or SDK configuration given to the CDK CLI or the toolkit doesn't reach it; set AWS_PROFILE or AWS_REGION in docker's environment instead.
//
// # Differences from upstream's helper
//
// These fix defects in upstream's helper:
//
//   - An ECR token that isn't valid base64 is malformed, where upstream's decodes what it can of it, so a valid login followed by anything else is taken as the login.
//   - When the user isn't in the user database, the home directory is $HOME, where upstream's helper fails.
package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"strings"

	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/config"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "docker-credential-cdk-assets: %v\n", err)
		os.Exit(1)
	}
}

// run runs the helper with args, its command line without the program's name.
// Docker parses whatever it writes to stdout, so on success that is only the login, and on failure nothing.
func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 1 || args[0] != "get" {
		return nil
	}
	c, err := readConfig(credentialsPath())
	if err != nil {
		return err
	}
	address, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return err
	}
	cfg.APIOptions = append(cfg.APIOptions, awsmiddleware.AddUserAgentKey("cdk-assets"))
	l, err := fetch(ctx, cfg, c, strings.TrimSpace(string(address)))
	if err != nil {
		return err
	}
	return json.MarshalWrite(stdout, l)
}
