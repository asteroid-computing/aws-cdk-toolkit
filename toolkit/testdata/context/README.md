# Context store golden files

`before.json` is a `cdk.context.json` as a person might have edited it.
`after.json` is what the TypeScript CLI writes after the updates in `TestContextFileFormat`, generated once with Node's built-in `JSON.stringify(value, undefined, 2)` plus a newline, as `Settings.save` writes it.
