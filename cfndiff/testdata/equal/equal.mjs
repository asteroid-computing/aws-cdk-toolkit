// Writes equal.golden.json: what upstream's deepEqual says of each pair of template values below, for the Go test of Equal to compare against (J.2-D9).
// The table is upstream's answer, unfixed: the Go test expects the opposite on the pairs J.2-D4's fix changes, which it lists as d4Pairs.
//
// Run it from the repository root with `node cfndiff/testdata/equal/equal.mjs`.
//
// deepEqual, dependsOnEqual and safeParseFloat are upstream's own code, copied from
// packages/@aws-cdk/cloudformation-diff/lib/diff/util.ts at aws/aws-cdk-cli commit 00fb6f633ebd6f4693afd4bc2e1519d6b53e0091,
// with only their types and comments removed. That code is Copyright Amazon.com, Inc. or its affiliates, under the Apache License 2.0.
//
// Every pair is two separately built values, so JavaScript's === never holds between two objects here; the Go test covers an object compared with itself.

import * as fs from 'node:fs';

// --- copied from upstream's util.ts ---

function deepEqual(lvalue, rvalue) {
  if (lvalue === rvalue) {
    return true;
  }
  if (((typeof lvalue === 'string' && typeof rvalue === 'boolean') ||
      (typeof lvalue === 'boolean' && typeof rvalue === 'string')) &&
      lvalue.toString() === rvalue.toString()) {
    return true;
  }
  if ((typeof lvalue === 'string' || typeof rvalue === 'string') &&
      safeParseFloat(lvalue) === safeParseFloat(rvalue)) {
    return true;
  }
  if (typeof lvalue !== typeof rvalue) {
    return false;
  }
  if (Array.isArray(lvalue) !== Array.isArray(rvalue)) {
    return false;
  }
  if (Array.isArray(lvalue) /* && Array.isArray(rvalue) */) {
    if (lvalue.length !== rvalue.length) {
      return false;
    }
    for (let i = 0 ; i < lvalue.length ; i++) {
      if (!deepEqual(lvalue[i], rvalue[i])) {
        return false;
      }
    }
    return true;
  }
  if (typeof lvalue === 'object' /* && typeof rvalue === 'object' */) {
    if (lvalue === null || rvalue === null) {
      return false;
    }
    const keys = Object.keys(lvalue);
    if (keys.length !== Object.keys(rvalue).length) {
      return false;
    }
    for (const key of keys) {
      if (!rvalue.hasOwnProperty(key)) {
        return false;
      }
      if (key === 'DependsOn') {
        if (!dependsOnEqual(lvalue[key], rvalue[key])) {
          return false;
        }
        continue;
      }
      if (!deepEqual(lvalue[key], rvalue[key])) {
        return false;
      }
    }
    return true;
  }
  return false;
}

function dependsOnEqual(lvalue, rvalue) {
  if (Array.isArray(lvalue) !== Array.isArray(rvalue)) {
    const array = Array.isArray(lvalue) ? lvalue : rvalue;
    const nonArray = Array.isArray(lvalue) ? rvalue : lvalue;

    if (array.length === 1 && deepEqual(array[0], nonArray)) {
      return true;
    }
    return false;
  }

  if (Array.isArray(lvalue) && Array.isArray(rvalue)) {
    if (lvalue.length !== rvalue.length) {
      return false;
    }
    const unmatched = rvalue.map((_, i) => i);
    for (const l of lvalue) {
      const at = unmatched.findIndex((i) => deepEqual(l, rvalue[i]));
      if (at === -1) {
        return false;
      }
      unmatched.splice(at, 1);
    }
    return true;
  }

  return false;
}

function safeParseFloat(str) {
  return Number(str);
}

// --- end of upstream's code ---

const out = 'cfndiff/testdata/equal/equal.golden.json';

// The pairs: every one J.2-D3 and J.2-D4 list, and the edges of each rule.
const pairs = [
  // === on scalars.
  ['a', 'a'], ['a', 'b'], ['a', 'A'], [1, 1], [1, 2], [0.1, 0.1], [null, null], [true, true], [true, false], [false, false],
  // A string and a bool.
  ['true', true], [true, 'true'], ['false', false], [false, 'false'], ['True', true], ['TRUE', true], ['true', false], ['false', true], [' true', true],
  ['1', true], [true, '1'], ['0', false], [false, '0'], ['', false], ['1.0', true], ['yes', true],
  // A string and a number.
  ['10', 10], [10, '10'], [' 10 ', 10], ['10.0', 10], ['1e1', 10], ['0x10', 16], ['0o17', 15], ['0b11', 3], ['', 0], [' ', 0], ['-0', 0], ['abc', 0], ['10a', 10], ['Infinity', 1e308],
  ['0.0.1', 0], ['1.2.3', 1.2], ['0.31.1-prod', 0.31], ['2021-10-23T06:07:08.000Z', 2021],
  // Two strings that read as the same number (J.2-D4).
  ['1.10', '1.1'], ['007', '7'], ['1e1', '10'], ['', '  '], ['0x10', '16'], ['0o17', '15'], ['+5', '5'], ['.5', '0.5'], ['Infinity', '+Infinity'],
  ['0.0.1', '0.0.2'], ['1.2.3', '1.2.4'], ['NaN', 'nan'], ['abc', 'abd'],
  // Number() of other values (J.2-D4).
  ['', null], [null, ''], ['0', null], ['null', null], ['0', false], ['1', true], ['5', ['5']], ['5', [5]], ['5', [[5]]], ['', []], ['0', []], ['', [null]], ['1,2', ['1', '2']], ['[object Object]', {}], ['0', {}],
  // Values of different kinds, without a string.
  [1, true], [0, false], [0, null], [null, false], [null, {}], [null, []], [[], {}], [1, [1]], [{}, []],
  // Arrays.
  [[], []], [['a'], ['a']], [['a', 'b'], ['b', 'a']], [['a'], ['a', 'a']], [['1', '2'], [1, 2]], [[true], ['true']], [[['a']], [['a']]], [[['a', 'b']], [['b', 'a']]],
  // Objects.
  [{}, {}], [{ a: 1 }, { a: 1 }], [{ a: 1 }, { b: 1 }], [{ a: 1 }, { a: 2 }], [{ a: 1 }, { a: 1, b: 2 }], [{ a: 1, b: 2 }, { b: 2, a: 1 }], [{ a: null }, {}], [{ a: null }, { a: null }], [{ a: null }, { b: null }],
  [{ a: '1' }, { a: 1 }], [{ a: { b: ['c'] } }, { a: { b: ['c'] } }], [{ a: { b: ['c'] } }, { a: { b: ['d'] } }], [{ 2: 'x', 10: 'y' }, { 10: 'y', 2: 'x' }],
  // DependsOn.
  [{ DependsOn: ['A', 'B'] }, { DependsOn: ['B', 'A'] }], [{ DependsOn: ['A', 'A', 'B'] }, { DependsOn: ['A', 'B', 'B'] }], [{ DependsOn: ['A', 'A', 'B'] }, { DependsOn: ['A', 'B', 'A'] }],
  [{ DependsOn: 'A' }, { DependsOn: ['A'] }], [{ DependsOn: ['A'] }, { DependsOn: 'A' }], [{ DependsOn: 'A' }, { DependsOn: 'A' }], [{ DependsOn: 'A' }, { DependsOn: 'B' }],
  [{ DependsOn: ['A', 'B'] }, { DependsOn: 'A' }], [{ DependsOn: 'A' }, { DependsOn: ['A', 'B'] }], [{ DependsOn: [] }, { DependsOn: [] }], [{ DependsOn: [] }, { DependsOn: 'A' }],
  [{ DependsOn: 5 }, { DependsOn: 5 }], [{ DependsOn: null }, { DependsOn: null }], [{ DependsOn: {} }, { DependsOn: {} }],
  [{ DependsOn: ['1'] }, { DependsOn: [1] }], [{ DependsOn: '1' }, { DependsOn: [1] }], [{ DependsOn: ['A', 'B'] }, { DependsOn: ['A', 'C'] }], [{ DependsOn: ['A', 'B', 'C'] }, { DependsOn: ['A', 'B'] }],
  [{ DependsOn: [['A', 'B']] }, { DependsOn: [['B', 'A']] }], [{ DependsOn: [{ x: 1 }, { y: 2 }] }, { DependsOn: [{ y: 2 }, { x: 1 }] }],
  [{ x: { DependsOn: ['A', 'B'] } }, { x: { DependsOn: ['B', 'A'] } }], [[{ DependsOn: ['A', 'B'] }], [{ DependsOn: ['B', 'A'] }]],
  [{ DependsOn: ['A', 'B'], x: 1 }, { DependsOn: ['B', 'A'], x: 1 }], [{ DependsOn: ['A', 'B'], x: 1 }, { DependsOn: ['B', 'A'], x: 2 }],
  [{ DependsOn: ['A', 'B'] }, { DependsOn: ['B', 'A'], x: 1 }], [{ dependsOn: ['A', 'B'] }, { dependsOn: ['B', 'A'] }], [{ DependsOn: ['A', 'B'] }, { Other: ['A', 'B'] }],
  [{ Properties: { DependsOn: ['A', 'B'] } }, { Properties: { DependsOn: ['B', 'A'] } }],
];

const rows = pairs.map(([a, b]) => '  ' + JSON.stringify([a, b, deepEqual(a, b)]));
fs.writeFileSync(out, `[\n${rows.join(',\n')}\n]\n`);
console.log(`wrote ${out}: ${pairs.length} pairs`);
