// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package toolkit

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// The diff of moved resources with IncludeMoves, against the AWS fake's CloudFormation model: the refactored fixture pair against its golden, and the stacks whose moves upstream never finds.

// newMovesEnv returns a diff env whose base credentials are for account 123456789012 in us-east-1, the fixtures' environment, since detecting moves reads the deployed stacks with the base credentials and no role.
func newMovesEnv(t *testing.T) *deployEnv {
	t.Helper()
	e := newDiffEnv(t)
	e.f.RegisterUser("123456789012", "AKIDMOVES", "")
	cfg := e.f.ConfigFor("us-east-1")
	cfg.Credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "AKIDMOVES", SecretAccessKey: "secret", Source: "awsfake"}, nil
	})
	for _, role := range []string{"deploy-role", "file-publishing-role", "lookup-role"} {
		e.f.RegisterRole("123456789012", "arn:aws:iam::123456789012:role/cdk-hnb659fds-"+role+"-123456789012-us-east-1", "11111", "123456789012")
	}
	tk, err := New(Options{Host: e.rec, AWS: AWSOptions{Config: &cfg}})
	if err != nil {
		t.Fatal(err)
	}
	e.tk = tk
	return e
}

// deployedRenamed sets up a stack named name deployed with the template file of a fixture, its resource from renamed under the logical ID to.
func (e *deployEnv) deployedRenamed(t *testing.T, name, path, from, to string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	e.m.CreateStackSync(awsfake.StackSetup{Name: name, TemplateBody: strings.Replace(string(b), `"`+from+`"`, `"`+to+`"`, 1)})
}

// wantMove fails the test unless r's move is want.
func wantMove(t *testing.T, r *cfndiff.ResourceDifference, want cfndiff.Move) {
	t.Helper()
	if r.Move == nil || *r.Move != want {
		t.Errorf("move = %+v, want %+v", r.Move, want)
	}
}

func TestDiffMoves(t *testing.T) {
	t.Run("refactored fixture", func(t *testing.T) {
		e := newMovesEnv(t)
		e.deployedFrom(t, "Inventory", fixtureFile(t, "refactored-before", "Inventory.template.json"))
		e.deployedFrom(t, "Orders", fixtureFile(t, "refactored-before", "Orders.template.json"))
		e.mustDiff(t, fixture("refactored-after"), DiffOptions{Method: &TemplateOnlyDiff{}, IncludeMoves: true})
		wantGolden(t, "refactored-moves", e.diffMessages())
	})
	t.Run("an environment-agnostic stack's moves are found by its resolved environment", func(t *testing.T) {
		e := newMovesEnv(t)
		e.deployedRenamed(t, "Stack1", fixtureFile(t, "exclude-refactor", "Stack1.template.json"), "MyBucketF68F3FF0", "OldBucket")
		res := e.mustDiff(t, fixture("exclude-refactor"), DiffOptions{Method: &TemplateOnlyDiff{}, IncludeMoves: true})
		wantMove(t, resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0"), cfndiff.Move{Direction: "from", StackName: "Stack1", LogicalID: "OldBucket"})
		wantMove(t, resource(t, res.Stacks[0].Diff, "OldBucket"), cfndiff.Move{Direction: "to", StackName: "Stack1", LogicalID: "MyBucketF68F3FF0"})
	})
	t.Run("a stack in a stage has its moves marked by its CloudFormation name", func(t *testing.T) {
		e := newMovesEnv(t)
		e.deployedRenamed(t, "Prod-Network", fixtureFile(t, "stages", "assembly-Prod/ProdNetwork2D2E7D69.template.json"), "Queue4A7E3555", "OldQueue")
		res := e.mustDiff(t, fixture("stages"), DiffOptions{Stacks: patterns("Prod/Network"), Method: &TemplateOnlyDiff{}, IncludeMoves: true})
		d := res.Stacks[0]
		wantMove(t, resource(t, d.Diff, "Queue4A7E3555"), cfndiff.Move{Direction: "from", StackName: "Prod-Network", LogicalID: "OldQueue"})
		if !strings.Contains(d.FormattedDiff.Diff, "Stack Prod/Network (") || !strings.Contains(d.FormattedDiff.Diff, "(OR move from Prod-Network.OldQueue via refactoring)") {
			t.Errorf("text:\n%s\nwant the display name in the header and the move", d.FormattedDiff.Diff)
		}
	})
	t.Run("a stack with its own name has its moves marked by its CloudFormation name", func(t *testing.T) {
		e := newMovesEnv(t)
		e.deployedRenamed(t, "consumer-with-its-own-name", fixtureFile(t, "cross-stack-references", "Consumer.template.json"), "BucketName742CD8B0", "OldName")
		res := e.mustDiff(t, fixture("cross-stack-references"), DiffOptions{Stacks: patterns("Consumer"), Method: &TemplateOnlyDiff{}, IncludeMoves: true})
		wantMove(t, resource(t, res.Stacks[0].Diff, "BucketName742CD8B0"), cfndiff.Move{Direction: "from", StackName: "consumer-with-its-own-name", LogicalID: "OldName"})
	})
	t.Run("without IncludeMoves nothing is marked", func(t *testing.T) {
		e := newMovesEnv(t)
		e.deployedRenamed(t, "Stack1", fixtureFile(t, "exclude-refactor", "Stack1.template.json"), "MyBucketF68F3FF0", "OldBucket")
		res := e.mustDiff(t, fixture("exclude-refactor"), DiffOptions{Method: &TemplateOnlyDiff{}})
		if r := resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0"); r.Move != nil {
			t.Errorf("move = %+v, want none", r.Move)
		}
	})
	t.Run("a failure to detect the moves fails the diff", func(t *testing.T) {
		e := newMovesEnv(t)
		e.f.OnError("ListStacks", http.StatusBadRequest, accessDeniedResponse)
		if _, err := e.diff(t, fixture("stack-with-bucket"), DiffOptions{Method: &TemplateOnlyDiff{}, IncludeMoves: true}); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
			t.Errorf("err = %v, want ListStacks' AccessDenied", err)
		}
	})
}
