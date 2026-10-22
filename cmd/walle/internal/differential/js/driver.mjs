// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// toolkit-lib's side of `./walle compare differential` (L.4): the published @aws-cdk/toolkit-lib and @aws-cdk/cloudformation-diff that package.json pins, run on the cases internal/tools/diffcheck runs the toolkit on.
//
// It reads a JSON array of cases on standard input and writes one JSON result per line on standard output, in the cases' order, in the form diffcheck writes; package differential describes both.
// `./walle compare differential` installs it with `npm ci --ignore-scripts` in a temporary directory and runs it with FORCE_COLOR=0, so chalk writes no colour.
// Nothing else may write to standard output, so the toolkit's messages are dropped.

import { createRequire } from 'node:module';
import * as fs from 'node:fs';

// Both packages are CommonJS.
const require = createRequire(import.meta.url);
const { Toolkit } = require('@aws-cdk/toolkit-lib');
const { fullDiff, formatDifferences, formatSecurityChanges } = require('@aws-cdk/cloudformation-diff');

const toolkit = new Toolkit({
  color: false,
  emojis: false,
  ioHost: {
    notify: async () => {},
    requestResponse: async (msg) => msg.defaultResponse,
  },
});

async function select(c) {
  try {
    const cx = await toolkit.fromAssemblyDirectory(c.assembly, { failOnMissingContext: false });
    const stacks = await toolkit.list(cx, { stacks: { strategy: c.strategy, patterns: c.patterns, expand: c.expand } });
    return { stacks: stacks.map((s) => s.id) };
  } catch (e) {
    return { error: e.name, message: e.message };
  }
}

function changeKind(d) {
  if (d.isAddition) {
    return 'addition';
  }
  if (d.isRemoval) {
    return 'removal';
  }
  return 'update';
}

function differences(diffs) {
  const out = {};
  for (const [name, d] of Object.entries(diffs)) {
    out[name] = { impact: d.changeImpact, different: d.isDifferent };
  }
  return out;
}

function collection(c) {
  const out = {};
  for (const [name, d] of Object.entries(c.changes)) {
    out[name] = changeKind(d);
  }
  return out;
}

// model normalizes a TemplateDiff as package differential describes it.
function model(diff) {
  const template = {};
  for (const [name, d] of [['AWSTemplateFormatVersion', diff.awsTemplateFormatVersion], ['Description', diff.description], ['Transform', diff.transform]]) {
    if (d !== undefined) {
      template[name] = changeKind(d);
    }
  }
  const resources = {};
  for (const [id, r] of Object.entries(diff.resources.changes)) {
    resources[id] = {
      change: changeKind(r),
      oldType: r.oldResourceType,
      newType: r.newResourceType,
      impact: r.changeImpact,
      // Upstream keeps every property and other key, changed or not, in fields TypeScript calls private.
      properties: differences(r.propertyDiffs),
      other: differences(r.otherDiffs),
    };
  }
  return {
    differenceCount: diff.differenceCount,
    template,
    conditions: collection(diff.conditions),
    mappings: collection(diff.mappings),
    metadata: collection(diff.metadata),
    outputs: collection(diff.outputs),
    parameters: collection(diff.parameters),
    unknown: collection(diff.unknown),
    resources,
    iamStatements: diff.iamChanges.summarizeStatements(),
    managedPolicies: diff.iamChanges.summarizeManagedPolicies(),
    securityGroupRules: diff.securityGroupChanges.summarize(),
    permissionsBroadened: diff.permissionsBroadened,
    permissionsAnyChanges: diff.permissionsAnyChanges,
  };
}

function diff(c) {
  const read = (file) => JSON.parse(fs.readFileSync(file, 'utf8'));
  let d;
  try {
    d = fullDiff(read(c.old), read(c.new), undefined, c.import);
  } catch (e) {
    return { error: e.name, message: e.message };
  }
  let text = '';
  const stream = { write: (s) => { text += s; return true; } };
  try {
    if (c.security) {
      formatSecurityChanges(stream, d, c.paths ?? {}, c.contextLines || undefined);
    } else {
      formatDifferences(stream, d, c.paths ?? {}, c.contextLines || undefined);
    }
  } catch (e) {
    text += `--- error: ${e.name}: ${e.message}\n`;
  }
  return { model: model(d), text };
}

const cases = JSON.parse(fs.readFileSync(0, 'utf8'));
for (const c of cases) {
  const result = c.select ? await select(c.select) : diff(c.diff);
  process.stdout.write(JSON.stringify({ name: c.name, ...result }) + '\n');
}
