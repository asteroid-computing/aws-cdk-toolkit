// Writes render.golden.json: what upstream's renderIntrinsics returns for each template value below, for the Go test of renderIntrinsics to compare against (J.4-D11).
// The table is upstream's answer, unfixed: the Go test expects the fixed answer on the rows J.4-D10's fix changes, where upstream throws, which it lists as d10Renders.
//
// Run it from the repository root with `node cfndiff/testdata/security/render.mjs`.
//
// renderIntrinsics and its helpers are upstream's own code, copied from
// packages/@aws-cdk/cloudformation-diff/lib/render-intrinsics.ts at aws/aws-cdk-cli commit 00fb6f633ebd6f4693afd4bc2e1519d6b53e0091,
// with only their types and comments removed. That code is Copyright Amazon.com, Inc. or its affiliates, under the Apache License 2.0.
//
// Each row is the value as JSON text and the result: JSON.stringify of it, "undefined", or, where upstream throws, "TypeError: " and Node's message.

import * as fs from 'node:fs';

// --- copied from upstream's render-intrinsics.ts ---

function renderIntrinsics(x) {
  if (Array.isArray(x)) {
    return x.filter(el => !isNoValue(el)).map(renderIntrinsics);
  }

  if (isNoValue(x)) {
    return undefined;
  }

  const intrinsic = getIntrinsic(x);
  if (intrinsic) {
    if (intrinsic.fn === 'Ref') {
      return '${' + intrinsic.args + '}';
    }
    if (intrinsic.fn === 'Fn::GetAtt') {
      return '${' + intrinsic.args[0] + '.' + intrinsic.args[1] + '}';
    }
    if (intrinsic.fn === 'Fn::Join') {
      return unCloudFormationFnJoin(intrinsic.args[0], intrinsic.args[1]);
    }
    return stringifyIntrinsic(intrinsic.fn, intrinsic.args);
  }

  if (typeof x === 'object' && x !== null) {
    const ret = {};
    for (const [key, value] of Object.entries(x)) {
      if (!isNoValue(value)) {
        ret[key] = renderIntrinsics(value);
      }
    }
    return ret;
  }
  return x;
}

function unCloudFormationFnJoin(separator, args) {
  if (Array.isArray(args)) {
    return args.filter(el => !isNoValue(el)).map(renderIntrinsics).join(separator);
  }
  return stringifyIntrinsic('Fn::Join', [separator, args]);
}

function stringifyIntrinsic(fn, args) {
  return JSON.stringify({ [fn]: renderIntrinsics(args) });
}

function getIntrinsic(x) {
  if (x === undefined || x === null || Array.isArray(x)) {
    return undefined;
  }
  if (typeof x !== 'object') {
    return undefined;
  }
  const keys = Object.keys(x);
  return keys.length === 1 && (keys[0] === 'Ref' || keys[0].startsWith('Fn::')) ? { fn: keys[0], args: x[keys[0]] } : undefined;
}

function isNoValue(x) {
  const int = getIntrinsic(x);
  return int && int.fn === 'Ref' && int.args === 'AWS::NoValue';
}

// --- end of copy ---

const out = 'cfndiff/testdata/security/render.golden.json';

const values = [
  // Scalars and plain values.
  'null', 'true', '1.5', '"text"', '[]', '{}', '[null, 1, "a"]', '{"a": null, "b": [1, {"c": 2}]}', '{"2": "b", "1": "a", "z": 0}',
  // Ref, with arguments of every kind.
  '{"Ref": "X"}', '{"Ref": 5}', '{"Ref": null}', '{"Ref": ["a", "b"]}', '{"Ref": [null, "a"]}', '{"Ref": {"a": 1}}', '{"Ref": true}', '{"Ref": "AWS::NoValue"}', '{"Ref": "AWS::Region"}',
  // NoValue where lists and objects drop it, and where they don't.
  '[{"Ref": "AWS::NoValue"}]', '[{"Fn::Sub": "AWS::NoValue"}]', '{"a": {"Ref": "AWS::NoValue"}, "b": 1}', '{"Ref": "AWS::NoValue", "x": 1}', '[[{"Ref": "AWS::NoValue"}]]',
  // Fn::GetAtt, indexed as JavaScript indexes.
  '{"Fn::GetAtt": ["A", "B"]}', '{"Fn::GetAtt": ["A", "B", "C"]}', '{"Fn::GetAtt": ["A"]}', '{"Fn::GetAtt": []}', '{"Fn::GetAtt": "A.B"}', '{"Fn::GetAtt": "A"}', '{"Fn::GetAtt": 5}', '{"Fn::GetAtt": {"0": "x", "1": "y"}}', '{"Fn::GetAtt": [{"Ref": "R"}, 1]}', '{"Fn::GetAtt": null}', '{"Fn::GetAtt": [null, ["a", "b"]]}', '{"Fn::GetAtt": "éa"}',
  // Fn::Join over literal lists, and over anything else.
  '{"Fn::Join": ["", ["a", "b"]]}', '{"Fn::Join": [",", []]}', '{"Fn::Join": ["-", [null, 1, true, ["x", "y"], {"a": 1}]]}', '{"Fn::Join": ["/", [{"Ref": "A"}, {"Fn::GetAtt": ["B", "Arn"]}, {"Fn::Join": [":", ["c", "d"]]}]]}',
  '{"Fn::Join": [5, ["a", "b"]]}', '{"Fn::Join": [null, ["a", "b"]]}', '{"Fn::Join": [["x", "y"], ["a", "b"]]}', '{"Fn::Join": [{"Ref": "AWS::NoValue"}, ["a", "b"]]}',
  '{"Fn::Join": []}', '{"Fn::Join": ["/"]}', '{"Fn::Join": ["/", "abc"]}', '{"Fn::Join": [{"Ref": "AWS::NoValue"}, {"Ref": "L"}]}', '{"Fn::Join": ["/", {"Ref": "AWS::NoValue"}]}', '{"Fn::Join": {"1": ["a", "b"]}}', '{"Fn::Join": {"0": "-", "1": ["a", "b"]}}', '{"Fn::Join": "ab"}', '{"Fn::Join": null}', '{"Fn::Join": [",", [null, null]]}',
  // Other intrinsics, written as JSON with their arguments rendered.
  '{"Fn::If": ["C", {"Ref": "A"}, {"Ref": "AWS::NoValue"}]}', '{"Fn::Sub": "${A}"}', '{"Fn::Select": [0, {"Fn::GetAZs": ""}]}', '{"Fn::Base64": {"Ref": "AWS::NoValue"}}', '{"Fn::Other": {"x": {"Ref": "AWS::NoValue"}}}', '{"Fn::": 1}',
  // Not intrinsics.
  '{"Ref": "A", "Other": 1}', '{"Fn:If": 1}', '{"ref": "A"}',
  // Errors inside a list or object propagate.
  '[{"Fn::GetAtt": null}]', '{"a": {"Fn::Join": null}}',
];

function run(s) {
  try {
    const r = renderIntrinsics(JSON.parse(s));
    return r === undefined ? 'undefined' : JSON.stringify(r);
  } catch (e) {
    if (e instanceof TypeError) {
      return 'TypeError: ' + e.message;
    }
    throw e;
  }
}

const rows = values.map((s) => [s, run(s)]);
// One row per line, so a change to the table shows as the rows that changed.
fs.writeFileSync(out, `[\n${rows.map((r) => ' ' + JSON.stringify(r)).join(',\n')}\n]\n`);
console.log(`wrote ${out}: ${rows.length} values`);
