// Writes entries.golden.json: the entries upstream's cdk-assets expands every asset manifest in the fixture corpus into, for the Go test to compare against (H.1-D6).
//
// Run it from the repository root with `node cloudassembly/testdata/asset-entries/expand.mjs`.
//
// The pinned CDK CLI bundles cdk-assets-lib without exporting it, so the expansion below is upstream's own code, copied from
// packages/@aws-cdk/cdk-assets-lib/lib/asset-manifest.ts at aws/aws-cdk-cli commit 00fb6f633ebd6f4693afd4bc2e1519d6b53e0091,
// with only its types removed. That code is Copyright Amazon.com, Inc. or its affiliates, under the Apache License 2.0.

import * as fs from 'node:fs';
import * as path from 'node:path';

// --- copied from upstream's asset-manifest.ts ---

class AssetManifest {
  constructor(directory, manifest) {
    this.directory = directory;
    this.manifest = manifest;
  }

  get entries() {
    return [
      ...makeEntries(this.manifest.files || {}, FileManifestEntry),
      ...makeEntries(this.manifest.dockerImages || {}, DockerImageManifestEntry),
    ];
  }
}

function makeEntries(assets, ctor) {
  const ret = new Array();
  for (const [assetId, asset] of Object.entries(assets)) {
    for (const [destId, destination] of Object.entries(asset.destinations)) {
      ret.push(new ctor(new DestinationIdentifier(assetId, destId), asset.displayName, asset.source, destination));
    }
  }
  return ret;
}

class FileManifestEntry {
  constructor(id, _displayName, source, destination) {
    this.id = id;
    this._displayName = _displayName;
    this.source = source;
    this.destination = destination;
    this.type = 'file';
    this.genericSource = source;
    this.genericDestination = destination;
  }

  displayName(includeDestination) {
    if (includeDestination) {
      return this._displayName ? `${this._displayName} (${this.id.destinationId})` : `${this.id}`;
    } else {
      return this._displayName ? this._displayName : this.id.assetId;
    }
  }
}

class DockerImageManifestEntry {
  constructor(id, _displayName, source, destination) {
    this.id = id;
    this._displayName = _displayName;
    this.source = source;
    this.destination = destination;
    this.type = 'docker-image';
    this.genericSource = source;
    this.genericDestination = destination;
  }

  displayName(includeDestination) {
    if (includeDestination) {
      return this._displayName ? `${this._displayName} (${this.id.destinationId})` : `${this.id}`;
    } else {
      return this._displayName ? this._displayName : this.id.assetId;
    }
  }
}

class DestinationIdentifier {
  constructor(assetId, destinationId) {
    this.assetId = assetId;
    this.destinationId = destinationId;
  }

  toString() {
    return this.destinationId ? `${this.assetId}:${this.destinationId}` : this.assetId;
  }
}

// --- end of upstream's code ---

const fixtures = 'internal/fixtures';
const out = 'cloudassembly/testdata/asset-entries/entries.golden.json';

function manifests(dir) {
  return fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = path.join(dir, e.name);
    return e.isDirectory() ? manifests(p) : e.name.endsWith('.assets.json') ? [p] : [];
  });
}

const golden = {};
for (const file of [...manifests(path.join(fixtures, 'testdata')), ...manifests(path.join(fixtures, 'synth'))].sort()) {
  const m = new AssetManifest(path.dirname(file), JSON.parse(fs.readFileSync(file, 'utf8')));
  golden[path.relative(fixtures, file).split(path.sep).join('/')] = m.entries.map((e) => ({
    id: `${e.id}`,
    assetId: e.id.assetId,
    destinationId: e.id.destinationId,
    type: e.type,
    label: e.displayName(false),
    labelWithDestination: e.displayName(true),
    source: e.source,
    destination: e.destination,
  }));
}
fs.writeFileSync(out, JSON.stringify(golden, undefined, 2) + '\n');
console.log(`wrote ${out}: ${Object.keys(golden).length} manifests`);
