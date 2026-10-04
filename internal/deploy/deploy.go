// Package deploy deploys, destroys and rolls back one stack at a time, as upstream's api/deployments does (EG-2).
//
// So far it has the rules for what a deployment sends CloudFormation besides the template (G.5): the stack's parameters, resolved from the values given, the deployed values and the template's defaults; its tags; its notification ARNs; its capabilities; and whether its termination protection changes.
//
// Four of upstream's defects are fixed:
//
//   - parameters that a deployment doesn't set keep their deployed values, as upstream documents and as the CDK CLI behaves, where upstream's library sets them to the template's defaults (G.5-D2); see [StackParameters];
//   - a parameter key such as "Stack:Param:x" is split at its first colon only, so that CloudFormation rejects the parameter "Param:x" by name, where upstream drops the ":x" and sets "Param" (G.5-D5);
//   - an SNS topic ARN in any partition is accepted, where upstream accepts only "aws" (G.5-D6);
//   - a template's default that isn't a string, such as the number 5, is compared with the deployed value as JavaScript's String() writes it, where upstream compares the number with a string and always finds a change (G.5-D7).
package deploy
