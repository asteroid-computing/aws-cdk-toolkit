// Writes matcher.golden.json: whether upstream's watch matcher, on picomatch 4.0.7, ignores each path of the list below as a file and as a directory, for each case below, for the Go test of Matcher to compare against.
//
// Run it from the repository root, after installing the pinned picomatch beside it:
//
//   npm ci --prefix internal/watch/testdata/picomatch
//   node internal/watch/testdata/picomatch/oracle.mjs
//
// normalizePattern, directoryPrefixGlobs and createIgnoreMatcher are upstream's own code, copied from
// packages/@aws-cdk/toolkit-lib/lib/util/glob-matcher.ts at aws/aws-cdk-cli commit c3b0413b0202cc73f8e8c5f8dd065230858cafac,
// with their types and comments removed and the rootDir option dropped, since the port matches paths relative to the root.
// That code is Copyright Amazon.com, Inc. or its affiliates, under the Apache License 2.0.

import * as fs from 'node:fs';
import { createRequire } from 'node:module';
import * as path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const picomatch = createRequire(path.join(here, 'package.json'))('picomatch');

// --- copied from upstream's glob-matcher.ts ---

function normalizePattern(pattern) {
  if (pattern.includes('*') || pattern.includes('?') || pattern.includes('[')) {
    return pattern;
  }
  const normalized = pattern.replace(/\/+$/, '');
  return `${normalized}/**`;
}

function directoryPrefixGlobs(pattern) {
  const segments = pattern.split('/');
  const prefixes = [];
  for (let i = 1; i <= segments.length; i++) {
    prefixes.push(segments.slice(0, i).join('/'));
  }
  return prefixes;
}

function createIgnoreMatcher(options) {
  const includePatterns = options.include && options.include.length > 0
    ? options.include.map(normalizePattern)
    : ['**'];
  const excludePatterns = (options.exclude ?? []).map(normalizePattern);
  const picomatchOptions = { dot: true };
  const includeMatcher = picomatch(includePatterns, picomatchOptions);
  const directoryMatcher = picomatch(includePatterns.flatMap(directoryPrefixGlobs), picomatchOptions);
  const excludeMatcher = excludePatterns.length > 0
    ? picomatch(excludePatterns, picomatchOptions)
    : () => false;
  return (filePath, stats) => {
    const normalizedPath = filePath.replace(/\\/g, '/');
    if (excludeMatcher(normalizedPath)) {
      return true;
    }
    if (stats?.isDirectory()) {
      return !directoryMatcher(normalizedPath);
    }
    if (stats?.isFile()) {
      return !includeMatcher(normalizedPath);
    }
    return !(includeMatcher(normalizedPath) || directoryMatcher(normalizedPath));
  };
}

// --- end of upstream's code ---

const FILE = { isFile: () => true, isDirectory: () => false };
const DIR = { isFile: () => false, isDirectory: () => true };

// The defaults upstream's watch excludes, then the patterns it always adds; from lib/actions/watch/private/helpers.ts and lib/toolkit/toolkit.ts.
const defaults = ['README.md', 'cdk*.json', 'package*.json', 'yarn.lock', 'pnpm-lock.yaml', 'bun.lockb', 'bun.lock', 'deno.lock', 'tsconfig*.json', '**/*.d.ts', 'test', 'requirements*.txt', 'source.bat', '**/__init__.py', '**/__pycache__', 'tests', '**/*.sln', '**/*.csproj', '**/*.fsproj', 'go.mod', 'go.sum', '**/*test.go'];
const always = ['.*', '**/.*', '**/.*/**', '**/node_modules/**'];

const paths = [
  '', 'file.ts', 'file.js', 'file.json', 'README.md', 'docs/README.md', 'src', 'src/file.ts', 'src/file.js', 'src/file.test.ts', 'src/nested', 'src/nested/file.ts', 'src/sub', 'src/sub/deep', 'src/sub/b.css',
  'lib', 'lib/index.ts', 'lib/stack.d.ts', 'test', 'test/file.ts', 'test/stack.test.ts', 'tests', 'tests/a.py', 'cdk', 'cdk/b.ts', 'my-dir', 'my-dir/file.ts', 'my-dir/nested/file.ts', 'other-dir', 'other-dir/file.ts', 'nested', 'nested/my-dir/file.ts',
  'node_modules', 'node_modules/pkg/index.js', 'src/node_modules', 'src/node_modules/pkg/index.ts', 'dist/bundle.js', 'cdk.out', 'cdk.out/manifest.json',
  '.gitignore', '.eslintrc', '.git', '.git/config', 'src/.hidden', 'src/.hidden/file.ts', 'src/.env',
  'go.mod', 'go.sum', 'main.go', 'main_test.go', 'pkg/stack_test.go', 'pkg/stack.go', 'go.mod/x',
  'cdk.json', 'cdk.context.json', 'package.json', 'package-lock.json', 'tsconfig.json', 'tsconfig.build.json', 'yarn.lock', 'requirements.txt', 'requirements-dev.txt',
  'app/__init__.py', '__init__.py', 'app/__pycache__', 'app/__pycache__/x.pyc', 'App.sln', 'src/App.csproj', 'src/App.fsproj',
  'a/b/c/d/e/f/g/h/i/j/file.ts', 'a/b/c/d/e/f/g/h/i/j/file.js', 'file with spaces.ts', 'file-with-dashes.ts', 'file_with_underscores.ts',
  'a.go', 'a.json', 'a.yaml', 'x1.ts', 'x2.ts', 'x4.ts', 'xb.ts', 'xd.ts', '{a}', '{a}/f', 'a', 'b', 'c', 'abc', 'abc/d', 'b/x', 'x.ts', 'x.ts/y', 'x*', 'x*/y', 'xy',
];

const cases = [
  {},
  { include: [] },
  { include: ['**'] },
  { include: ['**/*.ts'] },
  { include: ['src/**'] },
  { include: ['**/*.ts', '**/*.js'] },
  { include: ['src/**/*.ts'] },
  { include: ['**/*.ts'], exclude: ['**/node_modules/**'] },
  { include: ['src/**/*.ts', 'cdk/**/*.ts'] },
  { include: ['**/my-dir/*'] },
  { exclude: ['**/node_modules/**'] },
  { exclude: ['.*'] },
  { exclude: ['**/.*/**'] },
  { exclude: ['**/node_modules/**', '**/dist/**', '**/*.test.ts'] },
  { include: ['**/*.ts'], exclude: ['**/*.test.ts'] },
  { include: ['**'], exclude: ['**/node_modules/**', '**/cdk.out/**', '.*', '**/.*', '**/.*/**'] },
  { include: ['**/*.ts'], exclude: ['**/test/**'] },
  { include: ['my-dir'] },
  { exclude: ['my-dir'] },
  { include: ['my-dir/'] },
  { include: ['src/*.ts'] },
  { include: ['.'] },
  { include: ['src', 'lib'] },
  { include: ['**'], exclude: ['README.md', 'cdk*.json'] },
  { include: ['**'], exclude: ['README.md', 'cdk*.json', '**/*.d.ts', '**/*.js', 'tsconfig.json', 'package*.json', 'yarn.lock', 'node_modules', 'test', 'cdk.out/**', '**/.*', '**/.*/**', '**/node_modules/**'] },
  { include: ['**'], exclude: [...defaults, ...always] },
  { include: ['**'], exclude: ['cdk.out/**', ...always] },
  { include: ['**/*.{go,json}'] },
  { include: ['{src,lib}/**/*.ts'] },
  { include: ['x{1..3}.ts', 'x{b..d}.ts'] },
  { include: ['{a,b}'] },
  { include: ['{a}'] },
  { include: ['**/*.{ts,{go,yaml}}'] },
  { include: ['!src/**'] },
  { exclude: ['!**/*.ts'] },
  { include: ['./src'] },
  { include: ['src/[a-f]*.ts'] },
  { include: ['?.go'] },
  { exclude: ['**/b*/**'] },
  { exclude: ['a*/**'] },
  { exclude: ['*.ts/**'] },
  { exclude: ['x\\*/**'] },
  { exclude: ['x?/**'] },
  { include: ['**/*/**'] },
  { include: ['a/**/**'] },
];

// Each case's answers are a string with a character per path, "1" for ignored and "0" for observed; the root is never a directory here.
const answers = (ignore, stats) => paths.map((p) => (p === '' && stats === DIR) ? '-' : (ignore(p, stats) ? '1' : '0')).join('');
const out = cases.map((c) => {
  const ignore = createIgnoreMatcher(c);
  return { include: c.include ?? null, exclude: c.exclude ?? null, files: answers(ignore, FILE), dirs: answers(ignore, DIR) };
});

fs.writeFileSync(path.join(here, 'matcher.golden.json'), '{"paths": ' + JSON.stringify(paths) + ',\n"cases": [\n' + out.map((c) => JSON.stringify(c)).join(',\n') + '\n]}\n');
