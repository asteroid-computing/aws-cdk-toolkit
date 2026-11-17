// Writes digest.golden.json: the digests upstream's computeResourceDigests gives the resources of every directory of templates in the fixture corpus, and of each case of edge cases below, in both directions and in upstream's order, for the Go test of the digests to compare against (J.8-D4).
//
// Run it from the repository root with `node internal/refactor/testdata/digest/digest.mjs`, and again whenever the fixture corpus changes.
//
// computeResourceDigests, its helpers and ResourceGraph are upstream's own code, copied from packages/@aws-cdk/toolkit-lib/lib/api/refactoring/digest.ts and graph.ts at aws/aws-cdk-cli commit 00fb6f633ebd6f4693afd4bc2e1519d6b53e0091, with only their types and comments removed, and ToolkitError replaced by Error.
// That code is Copyright Amazon.com, Inc. or its affiliates, under the Apache License 2.0.
//
// The corpus's templates in a directory, other than empty files, are one set of stacks, named Stack1, Stack2 and so on in the order of their paths.
// Each file's SHA-256 is recorded with its digests, so the Go test can tell when the corpus has changed since the table was written.
// A case's templates are JSON text, read with JSON.parse, as the Go test reads them with cfntemplate.ParseJSON; its stacks are named as the corpus's, unless it names them.
// The cases leave out the inputs on which upstream throws a TypeError, such as a null resource, and those whose JavaScript reading the port departs from, such as an array of resources; the Go tests cover those.

import * as crypto from 'node:crypto';
import * as fs from 'node:fs';
import * as path from 'node:path';

// --- copied from upstream's digest.ts ---

function computeResourceDigests(stacks, direction = 'direct', propertyHashes = new Map()) {
  const exports = Object.fromEntries(
    stacks.flatMap((s) =>
      Object.values(s.template.Outputs ?? {})
        .filter((o) => o.Export != null && typeof o.Export.Name === 'string')
        .map((o) => [o.Export.Name, { stackName: s.stackName, value: o.Value }]),
    ),
  );

  const resources = Object.fromEntries(
    stacks.flatMap((s) => {
      return Object.entries(s.template.Resources ?? {})
        .filter(([_, res]) => res.Type !== 'AWS::CDK::Metadata')
        .map(([id, res]) => [`${s.stackName}.${id}`, res]);
    }),
  );

  const graph = direction == 'direct'
    ? ResourceGraph.fromStacks(stacks)
    : ResourceGraph.fromStacks(stacks).opposite();

  return computeDigestsInTopologicalOrder(graph, resources, exports, propertyHashes);
}

function computeDigestsInTopologicalOrder(graph, resources, exports, propertyHashes) {
  const nodes = graph.sortedNodes.filter(n => resources[n] != null);
  const result = {};
  for (const id of nodes) {
    const resource = resources[id];
    const depDigests = Array.from(graph.outNeighbors(id)).map((d) => result[d]);
    let propertiesHash = propertyHashes.get(resource);
    if (propertiesHash == null) {
      propertiesHash = hashObject(stripReferences(stripConstructPath(resource), exports));
      propertyHashes.set(resource, propertiesHash);
    }
    const toHash = resource.Type + propertiesHash + depDigests.join('');
    result[id] = crypto.createHash('sha256').update(toHash).digest('hex');
  }

  return result;
}

function hashObject(obj) {
  const hash = crypto.createHash('sha256');

  function addToHash(value) {
    if (value == null) {
      addToHash('null');
    } else if (typeof value === 'object') {
      if (Array.isArray(value)) {
        value.forEach(addToHash);
      } else {
        Object.keys(value)
          .sort()
          .forEach((key) => {
            hash.update(key);
            addToHash(value[key]);
          });
      }
    } else {
      hash.update(typeof value + value.toString());
    }
  }

  addToHash(obj);
  return hash.digest('hex');
}

function stripReferences(value, exports) {
  if (!value || typeof value !== 'object') return value;
  if (Array.isArray(value)) {
    return value.map(x => stripReferences(x, exports));
  }
  if ('Ref' in value) {
    return { __cloud_ref__: 'Ref' };
  }
  if ('Fn::GetAtt' in value) {
    return { __cloud_ref__: 'Fn::GetAtt' };
  }
  if ('Fn::ImportValue' in value) {
    const exp = exports[value['Fn::ImportValue']];
    if (exp != null) {
      const v = exp.value;
      if (v != null && typeof v === 'object') {
        if ('Ref' in v) {
          return { __cloud_ref__: 'Ref' };
        } else if ('Fn::GetAtt' in v) {
          return { __cloud_ref__: 'Fn::GetAtt' };
        }
      } else {
        return v;
      }
    }
  }
  const result = {};
  for (const [k, v] of Object.entries(value)) {
    if (k === 'DependsOn') {
      continue;
    }
    result[k] = stripReferences(v, exports);
  }
  return result;
}

function stripConstructPath(resource) {
  if (resource?.Metadata?.['aws:cdk:path'] == null) {
    return resource;
  }

  const { 'aws:cdk:path': _, ...metadata } = resource.Metadata;
  return { ...resource, Metadata: metadata };
}

// --- copied from upstream's graph.ts ---

class ResourceGraph {
  static fromStacks(stacks) {
    const exports = Object.fromEntries(
      stacks.flatMap((s) =>
        Object.values(s.template.Outputs ?? {})
          .filter((o) => o.Export != null && typeof o.Export.Name === 'string')
          .map((o) => [o.Export.Name, { stackName: s.stackName, value: o.Value }]),
      ),
    );

    const resources = Object.fromEntries(
      stacks.flatMap((s) =>
        Object.entries(s.template.Resources ?? {}).map(
          ([id, res]) => [`${s.stackName}.${id}`, res],
        ),
      ),
    );

    const edges = {};
    const reverseEdges = {};
    for (const id of Object.keys(resources)) {
      edges[id] = new Set();
      reverseEdges[id] = new Set();
    }

    const findDependencies = (stackName, value) => {
      if (!value || typeof value !== 'object') return [];
      if (Array.isArray(value)) {
        return value.flatMap((res) => findDependencies(stackName, res));
      }
      if ('Ref' in value) {
        return [`${stackName}.${value.Ref}`];
      }
      if ('Fn::GetAtt' in value) {
        const refTarget = Array.isArray(value['Fn::GetAtt'])
          ? value['Fn::GetAtt'][0]
          : value['Fn::GetAtt'].split('.')[0];
        return [`${stackName}.${refTarget}`];
      }
      if ('Fn::ImportValue' in value) {
        const exp = exports[value['Fn::ImportValue']];
        if (exp != null) {
          const v = exp.value;
          if (v != null && typeof v === 'object') {
            if ('Fn::GetAtt' in v) {
              const id = Array.isArray(v['Fn::GetAtt']) ? v['Fn::GetAtt'][0] : v['Fn::GetAtt'].split('.')[0];
              return [`${exp.stackName}.${id}`];
            }
            if ('Ref' in v) {
              return [`${exp.stackName}.${v.Ref}`];
            }
          }
          return [`${exp.stackName}.${v}`];
        }
      }
      const result = [];
      if ('DependsOn' in value) {
        if (Array.isArray(value.DependsOn)) {
          result.push(...value.DependsOn.map((r) => `${stackName}.${r}`));
        } else {
          result.push(`${stackName}.${value.DependsOn}`);
        }
      }
      result.push(...Object.values(value).flatMap((res) => findDependencies(stackName, res)));
      return result;
    };

    for (const [id, res] of Object.entries(resources)) {
      const stackName = id.split('.')[0];
      const deps = findDependencies(stackName, res || {});
      for (const dep of deps) {
        if (dep in resources && dep !== id) {
          edges[id].add(dep);
          reverseEdges[dep].add(id);
        }
      }
    }

    return new ResourceGraph(edges, reverseEdges);
  }

  constructor(edges, reverseEdges) {
    this.edges = edges;
    this.reverseEdges = reverseEdges;
  }

  get sortedNodes() {
    const result = [];
    const outDegree = Object.keys(this.edges).reduce((acc, k) => {
      acc[k] = this.edges[k].size;
      return acc;
    }, {});

    const queue = Object.keys(outDegree).filter((k) => outDegree[k] === 0);

    while (queue.length > 0) {
      const node = queue.shift();
      result.push(node);
      for (const nxt of this.reverseEdges[node]) {
        outDegree[nxt]--;
        if (outDegree[nxt] === 0) {
          queue.push(nxt);
        }
      }
    }
    return result;
  }

  inNeighbors(node) {
    if (!(node in this.edges)) {
      throw new Error(`Node ${node} not found in the graph`);
    }
    return Array.from(this.reverseEdges[node] || []);
  }

  outNeighbors(node) {
    if (!(node in this.edges)) {
      throw new Error(`Node ${node} not found in the graph`);
    }
    return Array.from(this.edges[node] || []);
  }

  opposite() {
    return new ResourceGraph(this.reverseEdges, this.edges);
  }
}

// --- the table ---

const out = 'internal/refactor/testdata/digest/digest.golden.json';
const corpusRoot = 'internal/fixtures';

const bucket = (props) => JSON.stringify({ Type: 'AWS::S3::Bucket', Properties: props });

// Each case is a list of templates, as JSON text, and optionally the names of their stacks.
const cases = [
  { name: 'null and "null" hash alike', templates: [`{"Resources":{"A":${bucket({ P: null })},"B":${bucket({ P: 'null' })}}}`] },
  { name: 'an empty object and an empty array hash alike', templates: [`{"Resources":{"A":${bucket({ P: {} })},"B":${bucket({ P: [] })},"C":${bucket({ P: [[], {}] })},"D":${bucket({ P: [] })}}}`] },
  { name: 'a number and its string differ', templates: [`{"Resources":{"A":${bucket({ P: 5 })},"B":${bucket({ P: '5' })},"C":${bucket({ P: true })},"D":${bucket({ P: 'true' })}}}`] },
  { name: 'an array and its elements run together', templates: [`{"Resources":{"A":${bucket({ P: ['a', 'b'] })},"B":${bucket({ P: ['ab'] })},"C":${bucket({ P: 'ab' })}}}`] },
  { name: 'numbers as JavaScript writes them', templates: ['{"Resources":{"A":{"Type":"T","Properties":{"P":1e21}},"B":{"Type":"T","Properties":{"P":1000000000000000000000}},"C":{"Type":"T","Properties":{"P":-0}},"D":{"Type":"T","Properties":{"P":0}},"E":{"Type":"T","Properties":{"P":0.1}},"F":{"Type":"T","Properties":{"P":1e-7}},"G":{"Type":"T","Properties":{"P":100}},"H":{"Type":"T","Properties":{"P":1e2}},"I":{"Type":"T","Properties":{"P":9007199254740993}},"J":{"Type":"T","Properties":{"P":1.5e300}},"K":{"Type":"T","Properties":{"P":123456789012}}}}'] },
  { name: 'keys sort by UTF-16 code units', templates: ['{"Resources":{"A":{"Type":"T","Properties":{"b":1,"B":2,"a":3,"é":4,"":5,"😀":6,"10":7,"9":8,"":9}},"B":{"Type":"T","Properties":{"😀":6,"":5}},"C":{"Type":"T","Properties":{"":5,"😀":6}}}}'] },
  { name: 'keys and values do not run together', templates: [`{"Resources":{"A":${bucket({ ab: 'c' })},"B":${bucket({ a: 'bc' })},"C":${bucket({ a: { b: 'c' } })}}}`] },
  // Upstream copies each object by assigning to a new {}, where __proto__ sets the prototype rather than adding a member, so the key isn't hashed; its references still count as dependencies.
  { name: '__proto__ members are not hashed', templates: ['{"Resources":{"Q":{"Type":"Q"},"A":{"Type":"T","Properties":{"__proto__":"s","P":1}},"B":{"Type":"T","Properties":{"P":1}},"C":{"Type":"T","Properties":{"N":{"__proto__":{"x":1},"y":2}}},"D":{"Type":"T","Properties":{"N":{"y":2}}},"E":{"Type":"T","__proto__":null,"Properties":{"P":1}},"F":{"Type":"T","Properties":{"P":1,"__proto__":{"Ref":"Q"}}},"G":{"Type":"T","Metadata":{"__proto__":[1],"aws:cdk:path":"S/G"},"Properties":{"P":1}},"H":{"Type":"T","Metadata":{},"Properties":{"P":1}},"I":{"Type":"T","Properties":{"L":[{"__proto__":5,"z":1}]}},"J":{"Type":"T","Properties":{"L":[{"z":1}]}}}}'] },
  { name: 'top-level attributes count', templates: ['{"Resources":{"A":{"Type":"T","Condition":"C1","DeletionPolicy":"Retain","UpdatePolicy":{"X":1}},"B":{"Type":"T","Condition":"C1","DeletionPolicy":"Retain","UpdatePolicy":{"X":1}},"C":{"Type":"T","DeletionPolicy":"Delete"}}}'] },
  { name: 'types', templates: ['{"Resources":{"A":{"Properties":{"P":1}},"B":{"Type":5,"Properties":{"P":1}},"C":{"Type":["a","b"],"Properties":{"P":1}},"D":{"Type":null,"Properties":{"P":1}},"E":{"Type":{"x":1}},"F":{"Type":"undefined","Properties":{"P":1}},"G":{"Type":"null","Properties":{"P":1}}}}'] },
  { name: 'resources that are not objects', templates: ['{"Resources":{"A":"abc","B":5,"C":[],"D":true,"E":false,"F":0,"G":"","H":[{"Ref":"A"}]}}'] },
  { name: 'Ref', templates: ['{"Resources":{"Q":{"Type":"Q"},"A":{"Type":"T","Properties":{"P":{"Ref":"Q"}}},"B":{"Type":"T","Properties":{"P":{"Ref":"Q","Other":1}}},"C":{"Type":"T","Properties":{"P":{"Ref":"Missing"}}},"D":{"Type":"T","Properties":{"P":{"Ref":5}}},"E":{"Type":"T","Properties":{"P":{"Ref":["Q"]}}},"F":{"Type":"T","Properties":{"P":{"Ref":null}}},"G":{"Type":"T","Properties":{"P":{"Ref":"AWS::Region"}}},"H":{"Type":"T","Properties":{"P":{"Ref":"H"}}}}}'] },
  { name: 'Fn::GetAtt', templates: ['{"Resources":{"Q":{"Type":"Q"},"A":{"Type":"T","Properties":{"P":{"Fn::GetAtt":["Q","Arn"]}}},"B":{"Type":"T","Properties":{"P":{"Fn::GetAtt":"Q.Arn"}}},"C":{"Type":"T","Properties":{"P":{"Fn::GetAtt":"Q"}}},"D":{"Type":"T","Properties":{"P":{"Fn::GetAtt":[]}}},"E":{"Type":"T","Properties":{"P":{"Fn::GetAtt":[null]}}},"F":{"Type":"T","Properties":{"P":{"Fn::GetAtt":[["Q"],"Arn"]}}},"G":{"Type":"T","Properties":{"P":{"Fn::GetAtt":["Missing","Arn"]}}}}}'] },
  { name: 'Ref and Fn::GetAtt differ', templates: ['{"Resources":{"Q1":{"Type":"Q"},"Q2":{"Type":"Q"},"A":{"Type":"T","Properties":{"P":{"Ref":"Q1"}}},"B":{"Type":"T","Properties":{"P":{"Fn::GetAtt":["Q2","Arn"]}}}}}'] },
  { name: 'DependsOn', templates: ['{"Resources":{"Q1":{"Type":"Q"},"Q2":{"Type":"Q","Properties":{"P":2}},"A":{"Type":"T","DependsOn":"Q1"},"B":{"Type":"T","DependsOn":["Q1","Q2"]},"C":{"Type":"T","DependsOn":["Q2","Q1"]},"D":{"Type":"T","DependsOn":"Missing"},"E":{"Type":"T","DependsOn":null},"F":{"Type":"T","Properties":{"Nested":{"DependsOn":"Q2"}}},"G":{"Type":"T","DependsOn":"G"},"H":{"Type":"T","DependsOn":[["Q1"]]},"I":{"Type":"T","DependsOn":"Q1","Properties":{"P":{"Ref":"Q1"}}}}}'] },
  { name: 'the order of dependencies', templates: ['{"Resources":{"Z":{"Type":"Z"},"Y":{"Type":"Y"},"X":{"Type":"X"},"A":{"Type":"T","DependsOn":"X","Properties":{"P":{"Ref":"Y"},"Q":{"Fn::GetAtt":["Z","Arn"]},"R":{"Ref":"Y"}}},"B":{"Type":"T","DependsOn":"Z","Properties":{"P":{"Ref":"X"},"Q":{"Ref":"Y"}}}}}'] },
  { name: 'integer-like logical IDs come first', templates: ['{"Resources":{"B":{"Type":"T","Properties":{"P":{"Ref":"10"}}},"10":{"Type":"Q"},"2":{"Type":"Q","Properties":{"P":1}},"A":{"Type":"T","Properties":{"P":{"Ref":"2"}}}}}'] },
  { name: 'cycles', templates: ['{"Resources":{"A":{"Type":"T","Properties":{"P":{"Ref":"B"}}},"B":{"Type":"T","Properties":{"P":{"Ref":"A"}}},"C":{"Type":"T","Properties":{"P":{"Ref":"A"}}},"D":{"Type":"T","Properties":{"P":{"Ref":"E"}}},"E":{"Type":"E"}}}'] },
  { name: 'a diamond', templates: ['{"Resources":{"Top":{"Type":"T","DependsOn":["L","R"]},"L":{"Type":"L","Properties":{"P":{"Ref":"Bottom"}}},"R":{"Type":"R","Properties":{"P":{"Fn::GetAtt":"Bottom.Arn"}}},"Bottom":{"Type":"B"}}}'] },
  { name: 'construct paths', templates: ['{"Resources":{"A":{"Type":"T","Metadata":{"aws:cdk:path":"S/A/Resource"}},"B":{"Type":"T","Metadata":{"aws:cdk:path":"S/B/Resource"}},"C":{"Type":"T","Metadata":{}},"D":{"Type":"T"},"E":{"Type":"T","Metadata":{"aws:cdk:path":null}},"F":{"Type":"T","Metadata":{"aws:cdk:path":"S/F","aws:asset:path":"asset.1"}},"G":{"Type":"T","Metadata":{"aws:asset:path":"asset.1"}},"H":{"Type":"T","Metadata":"aws:cdk:path"},"I":{"Type":"T","Metadata":{"aws:cdk:path":5}}}}'] },
  { name: 'AWS::CDK::Metadata', templates: ['{"Resources":{"CDKMetadata":{"Type":"AWS::CDK::Metadata","Properties":{"Analytics":"v2:deflate64:abc"}},"A":{"Type":"T","DependsOn":"CDKMetadata"},"B":{"Type":"T"},"C":{"Type":"T","Properties":{"P":{"Ref":"CDKMetadata"}}}}}'] },
  { name: 'sections', templates: ['{}', '{"Resources":null,"Outputs":null}', '{"Resources":{}}', '{"Outputs":{"O":"abc","P":{"Export":"x"},"Q":{"Export":{"Name":5},"Value":1}},"Resources":{"A":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"x"}}},"B":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"5"}}}}}'] },
  {
    name: 'Fn::ImportValue',
    templates: [
      '{"Resources":{"A":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"ref"}}},"B":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"att"}}},"C":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"attString"}}},"D":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"string"}}},"E":{"Type":"T","Properties":{"P":"Value"}},"F":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"number"}}},"G":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"null"}}},"H":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"missing"}}},"I":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"join"}}},"J":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"array"}}},"K":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"unknown"}}},"L":{"Type":"T","Properties":{"P":{"Fn::ImportValue":{"x":1}}}},"M":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"Bar"}}},"N":{"Type":"T","Properties":{"P":null}},"O":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"ref","DependsOn":"A"}}}}}',
      '{"Outputs":{"Ref":{"Value":{"Ref":"Bar"},"Export":{"Name":"ref"}},"Att":{"Value":{"Fn::GetAtt":["Bar","Arn"]},"Export":{"Name":"att"}},"AttString":{"Value":{"Fn::GetAtt":"Bar.Arn"},"Export":{"Name":"attString"}},"String":{"Value":"Value","Export":{"Name":"string"}},"Number":{"Value":5,"Export":{"Name":"number"}},"Null":{"Value":null,"Export":{"Name":"null"}},"Missing":{"Export":{"Name":"missing"}},"Join":{"Value":{"Fn::Join":["",["a",{"Ref":"Bar"}]]},"Export":{"Name":"join"}},"Array":{"Value":["Bar"],"Export":{"Name":"array"}},"Object":{"Value":"[object]","Export":{"Name":"[object Object]"}}},"Resources":{"Bar":{"Type":"B"},"Value":{"Type":"V"},"5":{"Type":"N"},"[object Object]":{"Type":"O"}}}',
    ],
  },
  { name: 'the last export of a name wins', templates: ['{"Resources":{"A":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"dup"}}}}}', '{"Outputs":{"O":{"Value":{"Ref":"X"},"Export":{"Name":"dup"}}},"Resources":{"X":{"Type":"X"}}}', '{"Outputs":{"O":{"Value":"plain","Export":{"Name":"dup"}}},"Resources":{"Y":{"Type":"Y"}}}'] },
  { name: 'identical resources in different stacks', templates: ['{"Resources":{"Q":{"Type":"Q"},"A":{"Type":"T","Properties":{"P":{"Ref":"Q"}}}}}', '{"Resources":{"Q":{"Type":"Q"},"A":{"Type":"T","Properties":{"P":{"Ref":"Q"}}}}}'] },
  { name: 'stacks of the same name', names: ['Same', 'Other', 'Same'], templates: ['{"Resources":{"A":{"Type":"T1"},"B":{"Type":"T","Properties":{"P":{"Ref":"A"}}}}}', '{"Resources":{"A":{"Type":"T1"}}}', '{"Resources":{"A":{"Type":"T2"},"C":{"Type":"T","DependsOn":"A"}}}'] },
  { name: 'a property hash shared between directions', templates: ['{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"my-bucket"},"Metadata":{"aws:cdk:path":"Stack/Bucket/Resource"}},"Topic":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket","Properties":{"DisplayName":"my-topic","Sub":{"Ref":"Bucket"}}}}}'] },
];

function digestsOf(stacks) {
  return {
    direct: Object.entries(computeResourceDigests(stacks, 'direct')),
    opposite: Object.entries(computeResourceDigests(stacks, 'opposite')),
  };
}

function walk(dir) {
  return fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = path.posix.join(dir, e.name);
    return e.isDirectory() ? walk(p) : [p];
  });
}

const byDir = {};
for (const file of [...walk(path.posix.join(corpusRoot, 'testdata')), ...walk(path.posix.join(corpusRoot, 'synth'))].sort()) {
  // A few of upstream's cloud-assembly-api fixtures have empty template files.
  if (!file.endsWith('.template.json') || fs.statSync(file).size === 0) continue;
  const rel = path.posix.relative(corpusRoot, file);
  (byDir[path.posix.dirname(rel)] ??= []).push(rel);
}

const corpus = Object.keys(byDir).sort().map((dir) => {
  const files = byDir[dir];
  const stacks = files.map((f, i) => ({ stackName: `Stack${i + 1}`, template: JSON.parse(fs.readFileSync(path.posix.join(corpusRoot, f), 'utf8')) }));
  const hashes = files.map((f) => crypto.createHash('sha256').update(fs.readFileSync(path.posix.join(corpusRoot, f))).digest('hex'));
  return { dir, files, hashes, ...digestsOf(stacks) };
});

const table = cases.map((c) => {
  const names = c.names ?? c.templates.map((_, i) => `Stack${i + 1}`);
  const stacks = c.templates.map((t, i) => ({ stackName: names[i], template: JSON.parse(t) }));
  return { name: c.name, names, templates: c.templates, ...digestsOf(stacks) };
});

// One row per line, so a change to the table shows as the rows that changed.
const rows = (list) => list.map((r) => '  ' + JSON.stringify(r)).join(',\n');
fs.writeFileSync(out, `{\n "corpus": [\n${rows(corpus)}\n ],\n "cases": [\n${rows(table)}\n ]\n}\n`);
console.log(`wrote ${out}: ${corpus.length} corpus directories, ${table.length} cases`);
