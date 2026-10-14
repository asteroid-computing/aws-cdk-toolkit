// Writes tostring.golden.json: what JavaScript's String(v) gives for each template value below, for the Go test of ToString to compare against (J.4-D11).
//
// Run it from the repository root with `node internal/cfntemplate/testdata/js/tostring.mjs`.
//
// Each value is written as JSON text and read with JSON.parse, as the Go test reads it with ParseJSON, so that negative zero and numbers JSON writes differently from String survive.

import * as fs from 'node:fs';

const out = 'internal/cfntemplate/testdata/js/tostring.golden.json';

const values = [
  'null', 'true', 'false',
  '0', '-0', '1', '-1', '1.5', '-1.5', '0.1', '100', '123456789012', '9007199254740993', '1e20', '1e21', '1.5e21', '1e300', '-1e21', '0.000001', '1e-6', '1e-7', '2.5e-7', '5e-324', '1.7976931348623157e308',
  '""', '"abc"', '"null"', '"[object Object]"', '"a,b"',
  '[]', '[null]', '[null,null]', '[1,null,2]', '["a","b"]', '[true,false]', '[[]]', '[[1,2],[3]]', '[[null],null]', '[[null,1],[2,null]]', '[{}]', '[{"a":1},"x"]', '[-0]', '[1e21]', '[""]', '["",""]',
  '{}', '{"a":1}', '{"Ref":"X"}', '{"0":"a","length":1}',
];

const rows = values.map((s) => [s, String(JSON.parse(s))]);
// One row per line, so a change to the table shows as the rows that changed.
fs.writeFileSync(out, `[\n${rows.map((r) => ' ' + JSON.stringify(r)).join(',\n')}\n]\n`);
console.log(`wrote ${out}: ${rows.length} values`);
