// Writes oracle.golden.json: what JavaScript's Number(string) and default sort give, for the Go tests of StringToNumber and CompareStrings to compare against (J.2-D9).
//
// Run it from the repository root with `node internal/cfntemplate/testdata/js/oracle.mjs`.

import * as fs from 'node:fs';

const out = 'internal/cfntemplate/testdata/js/oracle.golden.json';

// Strings for Number(): prefixes with and without a sign, exponents, a leading or trailing dot, Infinity in its spellings, underscores, every character JavaScript trims, and some it doesn't.
const numbers = [
  '', ' ', '\t\n\v\f\r', '10', ' 10 ', '+10', '-10', '010', '007', '7', '1.10', '1.1', '1.', '.5', '-.5', '+.5', '.', '+', '-', '+-1', '--1',
  '1e1', '1E1', '1e+1', '1e-1', '1e', '1e+', 'e1', '1.5e3', '.5e1', '5.e1', '.e1', '1e1.5', '1e400', '-1e400', '1e-400', '5e-324', '1e1000000', ' +1e-7 ',
  '0x10', '0X10', '-0x10', '+0x10', '0x', '0xg', '0x1p4', '0x1.8', '0x_1', '0x-1', '0x+1', '0o-7', '0b+1', '0o17', '0O17', '-0o17', '+0o17', '0o8', '0o', '0b101', '0B101', '-0b1', '0b2', '0b',
  '0x1fffffffffffff', '0x20000000000001', '0x20000000000003', '0xffffffffffffffffffffffffffffffff', '0x' + 'f'.repeat(300), '0b' + '1'.repeat(54), '0o' + '7'.repeat(20),
  'Infinity', '+Infinity', '-Infinity', 'infinity', 'INFINITY', 'inf', 'Inf', 'Infinityx', 'NaN', 'nan',
  '1_000', '1,000', '0.0.0', '1.2.3', '0.31.1-prod', '2021-10-23T06:07:08.000Z', 'true', 'false', 'null', 'undefined', '10n', '0x10n', '1 0',
  '-0', '+0', '0', '00', '-00', '0.0', '-0.0', '-0e5', '12345678901234567890', '0.1', '9007199254740993', '0.30000000000000004', '1' + '0'.repeat(400) + '.5e-400',
  ' 10 ', '﻿10', ' 10 ', '　10', '  10', '  10', ' 10 ', '᠎10', '​10', '\u008510', '\u0000' + '10',
  '١٠', '１０',
];

// Strings for the default sort, which compares UTF-16 code units: characters above U+FFFF sort before those from U+E000 to U+FFFF, unlike in UTF-8.
const strings = [
  'a', 'b', 'A', 'Z', '', 'aa', 'ab', 'a\u0000', '_', '~', '10', '2', '1', 'é', 'e', 'ÿ', 'Ā', '߿', 'ࠀ', '퟿',
  '', '', 'ﬁ', '﻿', '～', '�', '￿', '\u{10000}', '\u{1f600}', '\u{1f601}', '\u{10ffff}', 'z\u{10000}', 'z�', 'z￿', 'z', '\u{1f600}a', '�a',
];

const golden = {
  number: numbers.map((s) => {
    const n = Number(s);
    return [s, Object.is(n, -0) ? '-0' : String(n)];
  }),
  sort: [...strings].sort(),
};
// One row per line, so a change to the table shows as the rows that changed.
const rows = (a) => a.map((r) => '  ' + JSON.stringify(r)).join(',\n');
fs.writeFileSync(out, `{\n "number": [\n${rows(golden.number)}\n ],\n "sort": [\n${rows(golden.sort)}\n ]\n}\n`);
console.log(`wrote ${out}: ${golden.number.length} numbers, ${golden.sort.length} strings`);
