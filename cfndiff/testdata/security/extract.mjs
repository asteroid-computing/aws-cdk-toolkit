// Writes extract.golden.json: what upstream's IAM and security-group readers return for each value below, for the Go test of the extraction to compare against (J.4-D11).
// The table is upstream's answer, unfixed: the Go test expects the fixed answer on the rows J.4-D10's fix changes, where upstream throws, which it lists as d10Extracts, and on those J.4-D8's changes, which it lists as d8Extracts.
//
// Run it from the repository root with `node cfndiff/testdata/security/extract.mjs`.
//
// The functions below the copy marker are upstream's own code, copied from packages/@aws-cdk/cloudformation-diff/lib/render-intrinsics.ts, lib/util.ts, lib/diff/maybe-parsed.ts, lib/iam/statement.ts, lib/iam/managed-policy.ts, lib/iam/iam-identity-center.ts, lib/iam/iam-changes.ts and lib/network/*.ts
// at aws/aws-cdk-cli commit 00fb6f633ebd6f4693afd4bc2e1519d6b53e0091, with their types, comments and a debugger statement removed, classes' private readers turned into functions, the two SSO summaries turned into functions of their additions, and Statement.equal and SecurityGroupRule.equal left out.
// That code is Copyright Amazon.com, Inc. or its affiliates, under the Apache License 2.0.
//
// Each row is the reader, the logical ID, the value as JSON text, and the result as JSON text, or, where upstream throws, "TypeError: " and Node's message.
// A statement is written as its unwrapped _toJson with its negativity and rendered cells, a rule as its toJson with its descriptions, and an attachment with its ARN as String writes it.

import * as fs from 'node:fs';

// --- copied from upstream ---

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

function deepRemoveUndefined(x) {
  if (typeof x === undefined || x === null) {
    return x;
  }
  if (Array.isArray(x)) {
    return x.map(deepRemoveUndefined);
  }
  if (typeof x === 'object') {
    for (const [key, value] of Object.entries(x)) {
      x[key] = deepRemoveUndefined(value);
      if (x[key] === undefined) {
        delete x[key];
      }
    }
    return x;
  }
  return x;
}

function flatMap(xs, f) {
  const ret = new Array();
  for (const x of xs) {
    ret.push(...f(x));
  }
  return ret;
}

function mkParsed(value) {
  return { type: 'parsed', value };
}

function mkUnparseable(value) {
  return {
    type: 'unparseable',
    repr: typeof value === 'string' ? value : JSON.stringify(value),
  };
}

class Statement {
  constructor(statement) {
    if (typeof statement === 'string') {
      this.sid = undefined;
      this.effect = 'Unknown';
      this.resources = new Targets({}, '', '');
      this.actions = new Targets({}, '', '');
      this.principals = new Targets({}, '', '');
      this.condition = undefined;
      this.serializedIntrinsic = statement;
    } else {
      this.sid = expectString(statement.Sid);
      this.effect = expectEffect(statement.Effect);
      this.resources = new Targets(statement, 'Resource', 'NotResource');
      this.actions = new Targets(statement, 'Action', 'NotAction');
      this.principals = new Targets(statement, 'Principal', 'NotPrincipal');
      this.condition = statement.Condition;
      this.serializedIntrinsic = undefined;
    }
  }

  render() {
    return this.serializedIntrinsic
      ? {
        resource: this.serializedIntrinsic,
        effect: '',
        action: '',
        principal: this.principals.render(),
        condition: '',
      }
      : {
        resource: this.resources.render(),
        effect: this.effect,
        action: this.actions.render(),
        principal: this.principals.render(),
        condition: renderCondition(this.condition),
      };
  }

  _toJson() {
    return this.serializedIntrinsic
      ? mkUnparseable(this.serializedIntrinsic)
      : mkParsed(deepRemoveUndefined({
        sid: this.sid,
        effect: this.effect,
        resources: this.resources._toJson(),
        principals: this.principals._toJson(),
        actions: this.actions._toJson(),
        condition: this.condition,
      }));
  }

  get isNegativeStatement() {
    const notTarget = this.actions.not || this.principals.not || this.resources.not;
    return this.effect === 'Allow' ? notTarget : !notTarget;
  }
}

function parseStatements(x) {
  if (x === undefined) {
    x = [];
  }
  if (!Array.isArray(x)) {
    x = [x];
  }
  return x.map((s) => new Statement(s));
}

function parseLambdaPermission(x) {
  const statement = {
    Effect: 'Allow',
    Action: x.Action,
    Resource: x.FunctionName,
  };
  if (x.Principal !== undefined) {
    if (x.Principal === '*') {
      statement.Principal = '*';
    } else if (/^\d{12}$/.test(x.Principal)) {
      statement.Principal = { AWS: `arn:aws:iam::${x.Principal}:root` };
    } else {
      statement.Principal = { Service: x.Principal };
    }
  }
  if (x.SourceArn !== undefined) {
    if (statement.Condition === undefined) {
      statement.Condition = {};
    }
    statement.Condition.ArnLike = { 'AWS:SourceArn': x.SourceArn };
  }
  if (x.SourceAccount !== undefined) {
    if (statement.Condition === undefined) {
      statement.Condition = {};
    }
    statement.Condition.StringEquals = { 'AWS:SourceAccount': x.SourceAccount };
  }
  if (x.EventSourceToken !== undefined) {
    if (statement.Condition === undefined) {
      statement.Condition = {};
    }
    statement.Condition.StringEquals = { 'lambda:EventSourceToken': x.EventSourceToken };
  }
  return new Statement(statement);
}

class Targets {
  constructor(statement, positiveKey, negativeKey) {
    if (negativeKey in statement) {
      this.values = forceListOfStrings(statement[negativeKey]);
      this.not = true;
    } else {
      this.values = forceListOfStrings(statement[positiveKey]);
      this.not = false;
    }
    this.values.sort();
  }

  get empty() {
    return this.values.length === 0;
  }

  replaceEmpty(replacement) {
    if (this.empty) {
      this.values.push(replacement);
    }
  }

  replaceStar(replacement) {
    for (let i = 0; i < this.values.length; i++) {
      if (this.values[i] === '*') {
        this.values[i] = replacement;
      }
    }
    this.values.sort();
  }

  render() {
    return this.not
      ? this.values.map(s => `NOT ${s}`).join('\n')
      : this.values.join('\n');
  }

  _toJson() {
    return { not: this.not, values: this.values };
  }
}

function expectString(x) {
  return typeof x === 'string' ? x : undefined;
}

function expectEffect(x) {
  if (x === 'Allow' || x === 'Deny') {
    return x;
  }
  return 'Unknown';
}

function forceListOfStrings(x) {
  if (typeof x === 'string') {
    return [x];
  }
  if (typeof x === 'undefined' || x === null) {
    return [];
  }
  if (Array.isArray(x)) {
    return x.map(e => forceListOfStrings(e).join(','));
  }
  if (typeof x === 'object' && x !== null) {
    const ret = [];
    for (const [key, value] of Object.entries(x)) {
      ret.push(...forceListOfStrings(value).map(s => `${key}:${s}`));
    }
    return ret;
  }
  return [`${x}`];
}

function renderCondition(condition) {
  if (!condition || Object.keys(condition).length === 0) {
    return '';
  }
  const jsonRepresentation = JSON.stringify(condition, undefined, 2);
  const lines = jsonRepresentation.split('\n');
  return lines.slice(1, lines.length - 1).map(s => s.slice(2)).join('\n');
}

class ManagedPolicyAttachment {
  static parseManagedPolicies(identityArn, arns) {
    return typeof arns === 'string'
      ? [new ManagedPolicyAttachment(identityArn, arns)]
      : arns.map((arn) => new ManagedPolicyAttachment(identityArn, arn));
  }

  constructor(identityArn, managedPolicyArn) {
    this.identityArn = identityArn;
    this.managedPolicyArn = managedPolicyArn;
  }
}

function readIdentityPolicies(policies, logicalId) {
  if (policies === undefined || !Array.isArray(policies)) {
    return [];
  }
  const appliesToPrincipal = 'AWS:${' + logicalId + '}';
  return flatMap(policies, (policy) => {
    const unparsedStatement = policy.PolicyDocument?.Statement
      ? policy.PolicyDocument.Statement
      : policy;
    return defaultPrincipal(appliesToPrincipal, parseStatements(renderIntrinsics(unparsedStatement)));
  });
}

function readIdentityPolicyResource(properties) {
  if (properties === undefined) {
    return [];
  }
  properties = renderIntrinsics(properties);
  const principals = (properties.Groups || []).concat(properties.Users || []).concat(properties.Roles || []);
  return flatMap(principals, (principal) => {
    const ref = 'AWS:' + principal;
    return defaultPrincipal(ref, parseStatements(properties.PolicyDocument.Statement));
  });
}

function readPermissionSetInlinePolicy(policy, logicalId) {
  if (policy === undefined) {
    return [];
  }
  const appliesToResource = '${' + logicalId + '.Arn}';
  const appliesToPrincipal = 'AWS:${' + logicalId + '}';
  const statements = parseStatements(renderIntrinsics(policy.Statement));
  defaultResource(appliesToResource, statements);
  defaultPrincipal(appliesToPrincipal, statements);
  return statements;
}

function readResourceStatements(policy, logicalId) {
  if (policy === undefined) {
    return [];
  }
  const appliesToResource = '${' + logicalId + '.Arn}';
  return defaultResource(appliesToResource, parseStatements(renderIntrinsics(policy.Statement)));
}

function readResourcePolicyResource(properties) {
  if (properties === undefined) {
    return [];
  }
  properties = renderIntrinsics(properties);
  const policyKeys = Object.keys(properties).filter(key => key.indexOf('Policy') > -1);
  const resourceKeys = Object.keys(properties).filter(key => !policyKeys.includes(key) && !key.endsWith('Name'));
  let resources = resourceKeys.length === 1 ? properties[resourceKeys[0]] : ['???'];
  if (!Array.isArray(resources)) {
    resources = [resources];
  }
  return flatMap(resources, (resource) => {
    return defaultResource(resource, parseStatements(properties[policyKeys[0]].Statement));
  });
}

function readManagedPolicies(policyArns, logicalId) {
  if (!policyArns) {
    return [];
  }
  const rep = '${' + logicalId + '}';
  return ManagedPolicyAttachment.parseManagedPolicies(rep, renderIntrinsics(policyArns));
}

function readLambdaStatements(properties) {
  if (!properties) {
    return [];
  }
  return [parseLambdaPermission(renderIntrinsics(properties))];
}

function defaultPrincipal(principal, statements) {
  statements.forEach(s => s.principals.replaceEmpty(principal));
  statements.forEach(s => s.principals.replaceStar(principal));
  return statements;
}

function defaultResource(resource, statements) {
  statements.forEach(s => s.resources.replaceEmpty(resource));
  statements.forEach(s => s.resources.replaceStar(resource));
  return statements;
}

class SecurityGroupRule {
  constructor(ruleObject, groupRef) {
    this.ipProtocol = ruleObject.IpProtocol?.toString() || '*unknown*';
    this.fromPort = ruleObject.FromPort;
    this.toPort = ruleObject.ToPort;
    this.groupId = ruleObject.GroupId || groupRef || '*unknown*';
    this.peer =
        findFirst(ruleObject,
          ['CidrIp', 'CidrIpv6'],
          (ip) => ({ kind: 'cidr-ip', ip }))
        ||
        findFirst(ruleObject,
          ['DestinationSecurityGroupId', 'SourceSecurityGroupId'],
          (securityGroupId) => ({ kind: 'security-group', securityGroupId }))
        ||
        findFirst(ruleObject,
          ['DestinationPrefixListId', 'SourcePrefixListId'],
          (prefixListId) => ({ kind: 'prefix-list', prefixListId }));
  }

  describeProtocol() {
    if (this.ipProtocol === '-1') {
      return 'Everything';
    }
    const ipProtocol = this.ipProtocol.toUpperCase();
    if (this.fromPort === -1) {
      return `All ${ipProtocol}`;
    }
    if (this.fromPort === this.toPort) {
      return `${ipProtocol} ${this.fromPort}`;
    }
    return `${ipProtocol} ${this.fromPort}-${this.toPort}`;
  }

  describePeer() {
    if (this.peer) {
      switch (this.peer.kind) {
        case 'cidr-ip':
          if (this.peer.ip === '0.0.0.0/0') {
            return 'Everyone (IPv4)';
          }
          if (this.peer.ip === '::/0') {
            return 'Everyone (IPv6)';
          }
          return `${this.peer.ip}`;
        case 'prefix-list': return `${this.peer.prefixListId}`;
        case 'security-group': return `${this.peer.securityGroupId}`;
      }
    }
    return '?';
  }

  toJson() {
    return {
      groupId: this.groupId,
      ipProtocol: this.ipProtocol,
      fromPort: this.fromPort,
      toPort: this.toPort,
      peer: this.peer,
    };
  }
}

function findFirst(obj, keys, fn) {
  for (const key of keys) {
    try {
      if (key in obj) {
        return fn(obj[key]);
      }
    } catch (e) {
    }
  }
  return undefined;
}

function readInlineRules(rules, logicalId) {
  if (!rules || !Array.isArray(rules)) {
    return [];
  }
  const ref = '${' + logicalId + '.GroupId}';
  return rules.flatMap((r) => {
    const rendered = renderIntrinsics(r);
    return typeof rendered === 'object' ? [new SecurityGroupRule(rendered, ref)] : [];
  });
}

function readRuleResource(resource) {
  if (!resource) {
    return [];
  }
  return [new SecurityGroupRule(renderIntrinsics(resource))];
}

class SsoPermissionSet {
  constructor(props) {
    this.cfnLogicalId = props.cfnLogicalId;
    this.name = props.name;
    this.ssoInstanceArn = props.ssoInstanceArn;
    this.ssoPermissionsBoundary = props.ssoPermissionsBoundary;
    this.ssoCustomerManagedPolicyReferences = props.ssoCustomerManagedPolicyReferences;
  }
}

class SsoInstanceACAConfig {
  constructor(props) {
    this.cfnLogicalId = props.cfnLogicalId;
    this.ssoInstanceArn = props.ssoInstanceArn;
    this.accessControlAttributes = props.accessControlAttributes;
  }
}

function readSsoInstanceACAConfigs(properties, logicalId) {
  if (properties === undefined) {
    return [];
  }
  properties = renderIntrinsics(properties);
  return [new SsoInstanceACAConfig({
    cfnLogicalId: '${' + logicalId + '}',
    ssoInstanceArn: properties.InstanceArn,
    accessControlAttributes: properties.AccessControlAttributes,
  })];
}

function readSsoPermissionSet(properties, logicalId) {
  if (properties === undefined) {
    return [];
  }
  properties = renderIntrinsics(properties);
  return [new SsoPermissionSet({
    cfnLogicalId: '${' + logicalId + '}',
    name: properties.Name,
    ssoInstanceArn: properties.InstanceArn,
    ssoCustomerManagedPolicyReferences: properties.CustomerManagedPolicyReferences,
    ssoPermissionsBoundary: properties.PermissionsBoundary,
  })];
}

function summarizeSsoInstanceACAConfigs(additions) {
  const ret = [];
  const header = ['', 'Resource', 'InstanceArn', 'AccessControlAttributes'];

  function formatAccessControlAttribute(aca) {
    return `Key: ${aca?.Key}, Values: [${aca?.Value?.Source.join(', ')}]`;
  }

  for (const att of additions) {
    ret.push([
      '+',
      att.cfnLogicalId || '',
      att.ssoInstanceArn || '',
      att.accessControlAttributes?.map(formatAccessControlAttribute).join('\n') || '',
    ].map(s => chalk.green(s)));
  }
  ret.sort(makeComparator((row) => [row[1]]));
  ret.splice(0, 0, header);
  return ret;
}

function summarizeSsoPermissionSets(additions) {
  const ret = [];
  const header = ['', 'Resource', 'InstanceArn', 'PermissionSet name', 'PermissionsBoundary', 'CustomerManagedPolicyReferences'];

  function formatManagedPolicyRef(s) {
    return `Name: ${s?.Name || ''}, Path: ${s?.Path || ''}`;
  }

  function formatSsoPermissionsBoundary(ssoPb) {
    if (ssoPb?.ManagedPolicyArn !== undefined) {
      return `ManagedPolicyArn: ${ssoPb?.ManagedPolicyArn || ''}`;
    } else if (ssoPb?.CustomerManagedPolicyReference !== undefined) {
      return `CustomerManagedPolicyReference: {\n  ${formatManagedPolicyRef(ssoPb?.CustomerManagedPolicyReference)}\n}`;
    } else {
      return '';
    }
  }

  for (const att of additions) {
    ret.push([
      '+',
      att.cfnLogicalId || '',
      att.ssoInstanceArn || '',
      att.name || '',
      formatSsoPermissionsBoundary(att.ssoPermissionsBoundary),
      att.ssoCustomerManagedPolicyReferences?.map(formatManagedPolicyRef).join('\n') || '',
    ].map(s => chalk.green(s)));
  }
  ret.sort(makeComparator((row) => [row[1]]));
  ret.splice(0, 0, header);
  return ret;
}

function makeComparator(keyFn) {
  return (a, b) => {
    const keyA = keyFn(a);
    const keyB = keyFn(b);
    const len = Math.min(keyA.length, keyB.length);
    for (let i = 0; i < len; i++) {
      const c = compare(keyA[i], keyB[i]);
      if (c !== 0) {
        return c;
      }
    }
    return keyA.length - keyB.length;
  };
}

function compare(a, b) {
  if (a < b) {
    return -1;
  }
  if (b < a) {
    return 1;
  }
  return 0;
}

// --- end of copy ---

// chalk with colour off, which writes its argument as '' + argument does.
const chalk = { green: (s) => '' + s };

const out = 'cfndiff/testdata/security/extract.golden.json';

const statement = (s) => {
  const j = s._toJson();
  return { json: j.type === 'parsed' ? j.value : j, negative: s.isNegativeStatement, render: s.render() };
};
const rule = (r) => ({ json: deepRemoveUndefined(r.toJson()), protocol: r.describeProtocol(), peer: r.describePeer() });

const readers = {
  statement: (v) => [statement(new Statement(v))],
  lambda: (v) => readLambdaStatements(v).map(statement),
  identityPolicies: (v, id) => readIdentityPolicies(v, id).map(statement),
  identityPolicyResource: (v) => readIdentityPolicyResource(v).map(statement),
  resourceStatements: (v, id) => readResourceStatements(v, id).map(statement),
  permissionSetInlinePolicy: (v, id) => readPermissionSetInlinePolicy(v, id).map(statement),
  resourcePolicyResource: (v) => readResourcePolicyResource(v).map(statement),
  managedPolicies: (v, id) => readManagedPolicies(v, id).map((a) => ({ identityArn: a.identityArn, managedPolicyArn: '' + a.managedPolicyArn })),
  inlineRules: (v, id) => readInlineRules(v, id).map(rule),
  ruleResource: (v) => readRuleResource(v).map(rule),
  permissionSetSummary: (v, id) => summarizeSsoPermissionSets(readSsoPermissionSet(v, id)),
  acaSummary: (v, id) => summarizeSsoInstanceACAConfigs(readSsoInstanceACAConfigs(v, id)),
};

const S = (s) => JSON.stringify(s);
const doc = (...statements) => ({ Version: '2012-10-17', Statement: statements });
const allow = { Effect: 'Allow', Action: 's3:*', Resource: '*' };

const cases = [
  // Statements: every kind of value, targets of every kind, effects and conditions.
  ['statement', 'X', '"text"'], ['statement', 'X', '""'], ['statement', 'X', 'null'], ['statement', 'X', '5'], ['statement', 'X', 'true'], ['statement', 'X', '[]'], ['statement', 'X', '{}'],
  ['statement', 'X', S({ Sid: 'a', Effect: 'Allow', Action: ['b', 'a', 'B', '*'], Resource: 'r', Principal: { AWS: ['x', 'y'], Service: 's' } })],
  ['statement', 'X', S({ Sid: 5, Effect: 'allow', Action: [['a', 'b'], { k: ['v', 'w'] }, 1, true, null, ['x', null]], NotResource: null, Condition: null })],
  ['statement', 'X', S({ Effect: 'Deny', NotAction: 'a', Principal: '*', Condition: { StringEquals: { k: 'v' }, Bool: { b: 'true' } } })],
  ['statement', 'X', S({ Effect: { Ref: 'E' }, Action: 'a', Condition: {} })],
  ['statement', 'X', S({ Effect: 'Allow', Action: 'a', Condition: [] })], ['statement', 'X', S({ Effect: 'Allow', Action: 'a', Condition: ['x', { y: 1 }] })], ['statement', 'X', S({ Effect: 'Allow', Action: 'a', Condition: 'text' })], ['statement', 'X', S({ Effect: 'Allow', Action: 'a', Condition: 5 })], ['statement', 'X', S({ Effect: 'Allow', Action: 'a', Condition: { a: [] } })],
  ['statement', 'X', S({ Action: ['b', 'é', 'A', '\u{1f600}', '￿', '10', '9'] })],
  ['statement', 'X', S({ NotPrincipal: { AWS: 'me' }, Effect: 'Allow' })], ['statement', 'X', S({ NotPrincipal: { AWS: 'me' }, Effect: 'Deny' })], ['statement', 'X', S({ NotPrincipal: { AWS: 'me' } })],
  // Lambda permissions.
  ['lambda', 'X', S({ Action: 'lambda:InvokeFunction', FunctionName: { Ref: 'F' }, Principal: '123456789012' })],
  ['lambda', 'X', S({ Action: 'a', FunctionName: 'f', Principal: 123456789012 })], ['lambda', 'X', S({ Action: 'a', FunctionName: 'f', Principal: ['123456789012'] })], ['lambda', 'X', S({ Action: 'a', FunctionName: 'f', Principal: '1234567890123' })], ['lambda', 'X', S({ Action: 'a', FunctionName: 'f', Principal: null })], ['lambda', 'X', S({ Action: 'a', Principal: { 'Fn::If': ['C', '*', 's'] } })],
  ['lambda', 'X', S({ Action: 'a', SourceAccount: '1', EventSourceToken: 't', SourceArn: 'arn' })], ['lambda', 'X', S({ SourceArn: null })],
  ['lambda', 'X', '"text"'], ['lambda', 'X', '[]'], ['lambda', 'X', '0'], ['lambda', 'X', 'null'], ['lambda', 'X', S({ Ref: 'AWS::NoValue' })], ['lambda', 'X', S({ 'Fn::If': ['C', {}, {}] })],
  // Inline identity policies.
  ['identityPolicies', 'Id', S([{ PolicyName: 'p', PolicyDocument: doc(allow, { Effect: 'Allow', Action: 'a', Principal: '*' }) }])],
  ['identityPolicies', 'Id', S([{ PolicyName: 'p' }])], ['identityPolicies', 'Id', S(['text', 5, []])], ['identityPolicies', 'Id', S([null])], ['identityPolicies', 'Id', S([{ Ref: 'AWS::NoValue' }])], ['identityPolicies', 'Id', S([{ PolicyDocument: { Statement: '' } }])], ['identityPolicies', 'Id', S([{ PolicyDocument: { Statement: [] } }])], ['identityPolicies', 'Id', S([{ PolicyDocument: 'doc' }])], ['identityPolicies', 'Id', S([{ PolicyDocument: null }])], ['identityPolicies', 'Id', S([{ PolicyDocument: { Statement: { Ref: 'AWS::NoValue' } } }])], ['identityPolicies', 'Id', S([{ PolicyDocument: { Statement: [null] } }])], ['identityPolicies', 'Id', S([{ PolicyDocument: { 'Fn::If': ['C', doc(allow), doc(allow)] } }])],
  ['identityPolicies', 'Id', S([{ PolicyDocument: { Statement: 0 } }, { PolicyName: 'q', PolicyDocument: { Statement: false } }])],
  ['identityPolicies', 'Id', S({ 'Fn::If': ['C', [], []] })], ['identityPolicies', 'Id', 'null'],
  // Identity-policy resources.
  ['identityPolicyResource', 'X', S({ Roles: [{ Ref: 'R' }, 'r2'], Users: ['u'], Groups: ['g'], PolicyDocument: doc(allow) })],
  ['identityPolicyResource', 'X', S({ Groups: { Ref: 'GroupsParam' }, Users: ['u'], PolicyDocument: doc(allow) })], ['identityPolicyResource', 'X', S({ Users: { Ref: 'UsersParam' }, PolicyDocument: doc(allow) })], ['identityPolicyResource', 'X', S({ Groups: 'é\u{1f600}', PolicyDocument: doc(allow) })],
  ['identityPolicyResource', 'X', S({ Groups: 5, PolicyDocument: doc(allow) })], ['identityPolicyResource', 'X', S({ Groups: { a: 1 }, PolicyDocument: doc(allow) })], ['identityPolicyResource', 'X', S({ Groups: '', Roles: [null, 5], PolicyDocument: doc(allow) })],
  ['identityPolicyResource', 'X', S({ Roles: ['r'] })], ['identityPolicyResource', 'X', S({ Roles: ['r'], PolicyDocument: null })], ['identityPolicyResource', 'X', S({ Roles: ['r'], PolicyDocument: 'doc' })], ['identityPolicyResource', 'X', S({ PolicyDocument: doc(allow) })], ['identityPolicyResource', 'X', S({ RoleName: 'r', PolicyName: 'p', PolicyDocument: doc(allow) })],
  ['identityPolicyResource', 'X', 'null'], ['identityPolicyResource', 'X', S({ Ref: 'AWS::NoValue' })], ['identityPolicyResource', 'X', '"text"'], ['identityPolicyResource', 'X', '[]'],
  // Inline resource policies.
  ['resourceStatements', 'Res', S(doc(allow, { Effect: 'Allow', Action: 'a', Resource: ['*', 'x'] }))], ['resourceStatements', 'Res', S({ 'Fn::If': ['C', doc(allow), doc(allow)] })], ['resourceStatements', 'Res', 'null'], ['resourceStatements', 'Res', '"text"'], ['resourceStatements', 'Res', '{}'], ['resourceStatements', 'Res', S({ Statement: { 'Fn::If': ['C', allow, allow] } })], ['resourceStatements', 'Res', S({ Statement: null })],
  ['resourceStatements', 'Res', S(doc({ Effect: 'Allow', Action: 'a', Resource: ['*', '(x'] }))],
  ['permissionSetInlinePolicy', 'PS', S(doc(allow, { Effect: 'Allow', Action: 'a', Principal: { AWS: '*' } }))], ['permissionSetInlinePolicy', 'PS', 'null'],
  // Resource-policy resources.
  ['resourcePolicyResource', 'X', S({ Bucket: { Ref: 'B' }, PolicyDocument: doc(allow) })], ['resourcePolicyResource', 'X', S({ Queues: [{ Ref: 'Q1' }, 'q2'], PolicyDocument: doc(allow) })], ['resourcePolicyResource', 'X', S({ Queues: [], PolicyDocument: doc(allow) })],
  ['resourcePolicyResource', 'X', S({ PolicyDocument: doc(allow) })], ['resourcePolicyResource', 'X', S({ A: 'a', B: 'b', PolicyDocument: doc(allow) })], ['resourcePolicyResource', 'X', S({ TopicName: 'n', Topics: ['t'], PolicyDocument: doc(allow), OtherPolicy: doc() })],
  ['resourcePolicyResource', 'X', S({ Bucket: 'b', PolicyDocument: { Ref: 'AWS::NoValue' } })], ['resourcePolicyResource', 'X', S({ Bucket: 'b', PolicyDocument: null })], ['resourcePolicyResource', 'X', S({ Bucket: 'b', PolicyDocument: 'text' })], ['resourcePolicyResource', 'X', S({ Bucket: 'b' })],
  ['resourcePolicyResource', 'X', S({ Bucket: 'b', MyPolicyDoc: doc(allow) })],
  ['resourcePolicyResource', 'X', 'null'], ['resourcePolicyResource', 'X', '"ab"'], ['resourcePolicyResource', 'X', '[[]]'], ['resourcePolicyResource', 'X', '5'],
  // Managed policies.
  ['managedPolicies', 'R', S(['arn:a', { Ref: 'P' }, { 'Fn::If': ['C', 'x', 'y'] }, null, 5, { Ref: 'AWS::NoValue' }])], ['managedPolicies', 'R', S({ 'Fn::If': ['C', ['a'], ['b']] })], ['managedPolicies', 'R', '"arn"'], ['managedPolicies', 'R', '[]'], ['managedPolicies', 'R', '""'], ['managedPolicies', 'R', '0'],
  ['managedPolicies', 'R', '5'], ['managedPolicies', 'R', 'true'], ['managedPolicies', 'R', S({ a: 1 })], ['managedPolicies', 'R', S({ Ref: 'AWS::NoValue' })],
  // Inline rules.
  ['inlineRules', 'SG', S([{ IpProtocol: 'tcp', FromPort: 22, ToPort: 22, CidrIp: '0.0.0.0/0' }, { IpProtocol: -1, CidrIpv6: '::/0' }, { IpProtocol: 'icmp', SourceSecurityGroupId: { 'Fn::GetAtt': ['O', 'GroupId'] } }])],
  ['inlineRules', 'SG', S([{ 'Fn::If': ['C', {}, {}] }, { Ref: 'AWS::NoValue' }, 'text', 5, [], {}])], ['inlineRules', 'SG', S([null])], ['inlineRules', 'SG', S({ 'Fn::If': ['C', [], []] })], ['inlineRules', 'SG', '[]'],
  ['inlineRules', 'SG', S([{ IpProtocol: '', GroupId: 0, FromPort: null, ToPort: 5, CidrIp: null }, { IpProtocol: ['t', 'cp'], GroupId: 'sg-1', FromPort: '80', ToPort: 80, DestinationPrefixListId: 'pl' }, { IpProtocol: null, FromPort: -1 }, { IpProtocol: 'é', FromPort: 1, ToPort: 2, CidrIp: 5 }])],
  ['inlineRules', 'SG', S([{ IpProtocol: 'tcp', SourcePrefixListId: 'pl', SourceSecurityGroupId: 'sg', CidrIpv6: '::/0' }, { IpProtocol: 'tcp', FromPort: 1, ToPort: -1, DestinationPrefixListId: 'pl', DestinationSecurityGroupId: 'sg2' }])],
  ['inlineRules', 'SG', S([{ IpProtocol: 'tcp', DestinationSecurityGroupId: 'sg', CidrIp: '1.1.1.1/32' }])],
  // SSO summaries, which throw when a list cell isn't a list.
  ['permissionSetSummary', 'PS', S({ Name: 'n', InstanceArn: 'i', PermissionsBoundary: { CustomerManagedPolicyReference: { Name: 'a', Path: '/p' } }, CustomerManagedPolicyReferences: [{ Name: 'x' }, null, 'text', { Path: 5 }] })],
  ['permissionSetSummary', 'PS', S({ Name: 0, PermissionsBoundary: { ManagedPolicyArn: null }, CustomerManagedPolicyReferences: null })], ['permissionSetSummary', 'PS', S({ PermissionsBoundary: 'pb', CustomerManagedPolicyReferences: [] })],
  ['permissionSetSummary', 'PS', S({ CustomerManagedPolicyReferences: { 'Fn::If': ['C', [], []] } })], ['permissionSetSummary', 'PS', S({ CustomerManagedPolicyReferences: false })], ['permissionSetSummary', 'PS', S({ CustomerManagedPolicyReferences: { Name: 'x' } })], ['permissionSetSummary', 'PS', S({ CustomerManagedPolicyReferences: 5 })],
  ['acaSummary', 'ACA', S({ InstanceArn: 'i', AccessControlAttributes: [{ Key: 'k', Value: { Source: ['a', null, 'b'] } }, null, 'text', { Key: null }, { Value: null }] })], ['acaSummary', 'ACA', S({ AccessControlAttributes: [{ Value: 'v' }] })],
  ['acaSummary', 'ACA', S({ InstanceArn: 'i', AccessControlAttributes: [] })], ['acaSummary', 'ACA', S({ AccessControlAttributes: null })],
  ['acaSummary', 'ACA', S({ AccessControlAttributes: { 'Fn::If': ['C', [], []] } })], ['acaSummary', 'ACA', S({ AccessControlAttributes: '' })], ['acaSummary', 'ACA', S({ AccessControlAttributes: { Key: 'k' } })],
  ['acaSummary', 'ACA', S({ AccessControlAttributes: [{ Key: 'k', Value: {} }] })], ['acaSummary', 'ACA', S({ AccessControlAttributes: [{ Key: 'k', Value: { Source: null } }] })], ['acaSummary', 'ACA', S({ AccessControlAttributes: [{ Key: 'k', Value: { Source: 's' } }] })], ['acaSummary', 'ACA', S({ AccessControlAttributes: [{ Key: 'k', Value: { Source: { Ref: 'L' } } }] })],
  // Rule resources.
  ['ruleResource', 'X', S({ GroupId: { Ref: 'G' }, IpProtocol: 'tcp', FromPort: 80, ToPort: 90, DestinationSecurityGroupId: 'sg' })], ['ruleResource', 'X', '"text"'], ['ruleResource', 'X', '5'], ['ruleResource', 'X', '[]'], ['ruleResource', 'X', '0'], ['ruleResource', 'X', 'null'], ['ruleResource', 'X', S({ Ref: 'AWS::NoValue' })], ['ruleResource', 'X', S({ 'Fn::If': ['C', {}, {}] })],
];

function run(reader, id, s) {
  try {
    return JSON.stringify(readers[reader](JSON.parse(s), id));
  } catch (e) {
    if (e instanceof TypeError) {
      return 'TypeError: ' + e.message;
    }
    throw e;
  }
}

const rows = cases.map(([reader, id, s]) => [reader, id, s, run(reader, id, s)]);
// One row per line, so a change to the table shows as the rows that changed.
fs.writeFileSync(out, `[\n${rows.map((r) => ' ' + JSON.stringify(r)).join(',\n')}\n]\n`);
console.log(`wrote ${out}: ${rows.length} cases`);
