# Changelog

## [0.5.0](https://github.com/asteroid-computing/aws-cdk-toolkit/compare/v0.4.0...v0.5.0) (2027-01-01)


### Features

* **toolkit:** refactor stacks ([#303](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/303)) ([35e5917](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/35e59170f77b25bb110f5ed17a8f705561931858))


### Bug Fixes

* move the upstream baseline to toolkit-lib 1.48.1 ([#299](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/299)) ([89c2e14](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/89c2e146c04f09e848b32c793ede3849d6153216))

## [0.4.0](https://github.com/asteroid-computing/aws-cdk-toolkit/compare/v0.3.0...v0.4.0) (2026-12-04)


### Features

* **toolkit:** deploy with CloudFormation rollback triggers ([#285](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/285)) ([3abc865](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/3abc8655ab7e22b81cead0af8481b05f47d9e208))
* **toolkit:** import resources ([#288](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/288)) ([3df1576](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/3df1576ad3164f8a9e9a92c3e61af4eca4a020c4))
* **toolkit:** migrate resources into a stack when deploying ([#286](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/286)) ([921cd73](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/921cd73b086a8ea5f56e7aca896aae88ead84b69))
* **toolkit:** show imports in the diff ([#289](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/289)) ([56ba7ec](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/56ba7ecf2d3caf2261d3adb9af001c5ba91d651f))

## [0.3.0](https://github.com/asteroid-computing/aws-cdk-toolkit/compare/v0.2.0...v0.3.0) (2026-12-03)


### Features

* **toolkit:** add the FromCdkAppDirectory source ([#283](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/283)) ([5e3e05c](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/5e3e05c9adb688556f4b135962e72cb9b250b945))
* **toolkit:** deploy on change ([#279](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/279)) ([4bc8ac2](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/4bc8ac2e96446fb60f6c205e5cd7ddc489b0402c))
* **toolkit:** trace logs while deploying ([#281](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/281)) ([21177d1](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/21177d15e40795efbafa42212862f93c04237f0b))
* **toolkit:** validate on change ([#282](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/282)) ([db9afff](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/db9afff4aa7b24365d09f21a4b2e327397ec8308))
* **toolkit:** watch a CDK app and synthesize on change ([#278](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/278)) ([8b11b1e](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/8b11b1e82a038c0ffc48cf0f1dbe3053fb19fdc1))

## [0.2.0](https://github.com/asteroid-computing/aws-cdk-toolkit/compare/v0.1.0...v0.2.0) (2026-12-02)


### Features

* **toolkit:** hotswap ECS, AppSync and CodeBuild ([#274](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/274)) ([11537b1](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/11537b16598380170b5f4050705f0b30dc7af7b2))
* **toolkit:** hotswap Lambda functions and bucket deployments ([#269](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/269)) ([ba7cf8d](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/ba7cf8d3ae963e97627b3032315c2a392f78b584))


### Bug Fixes

* move the upstream baseline to toolkit-lib 1.46.2 ([#267](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/267)) ([1320c50](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1320c50d99901e53e8413b15e8e4a0bed333605f))

## 0.1.0 (2026-12-01)


### Features

* **assets:** publish container image assets ([#181](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/181)) ([559386f](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/559386fe17ec4cac946370aa78298475b2453cfd))
* **assets:** publish file assets ([#178](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/178)) ([88c6223](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/88c62235b2a7f325f7651e662303c904f4a4e560))
* **cdkerr:** add the toolkit error type ([#107](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/107)) ([9ffe247](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/9ffe247c01d1531ab9003d725013dd103b5e699d))
* **cfndiff:** diff templates ([#173](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/173)) ([fc4c29f](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/fc4c29f0f222c3dbc0476aba1dec073217ae9fab))
* **cfndiff:** embed the resource spec table ([#166](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/166)) ([7ff0493](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/7ff0493468b873c8878b92b0f7ad1b4bc2e6dec0))
* **cfndiff:** encode the diff model as JSON ([#261](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/261)) ([bc5ccf2](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/bc5ccf2fbd120d166707139b5e362603552a3799))
* **cfndiff:** extract IAM and security-group changes ([#177](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/177)) ([c9158bb](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/c9158bb8a5152238247bc3a7c144bd3bc1b2327f))
* **cfndiff:** overlay a change set on the diff ([#176](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/176)) ([2967d24](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/2967d24c7713510cf22d0be0fea664322dc1ff86))
* **cfndiff:** render diffs as text ([#182](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/182)) ([1b1cb37](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1b1cb37e118fe1f5ae440cd41382398262597bc7))
* **cloudassembly:** add stack artifacts, environments and placeholders ([#119](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/119)) ([f7bec11](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/f7bec11e21827d8f1af94df740cd0d5566f54a4e))
* **cloudassembly:** add the manifest and asset manifest types ([#116](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/116)) ([23a3e45](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/23a3e458f16b7a23eeda506060e7d54c4b666a8d))
* **cloudassembly:** expand asset manifests into entries per destination ([#149](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/149)) ([aa729c0](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/aa729c0e4c0554a2ce67eec508e6a91c21635b7e))
* **cloudassembly:** load cloud assemblies ([#118](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/118)) ([be0d6a7](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/be0d6a7c54c9dfb54ebfadcb798154bd36eff7b0))
* **cloudassembly:** read the construct tree and resource metadata ([#121](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/121)) ([47bf1fa](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/47bf1fac6d8346ee3e176b0dac0ccb8177d683c2))
* **cloudassembly:** select stacks ([#120](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/120)) ([2e1856f](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/2e1856fe481ad5d89e5210a03cd24cfae9701f8e))
* **fixtures:** complete the fixture corpus ([#115](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/115)) ([8ba6a3e](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/8ba6a3e8b3da194c6c672d7c6318d131318bb0ad))
* **iohost:** add spans ([#110](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/110)) ([0e2d649](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/0e2d649803fedc141036ec559fbcf5de5bdc3249))
* **iohost:** add the console, slog and recording hosts ([#111](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/111)) ([27435ac](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/27435acc88c9144606ab52f08f32c97c06d3b43e))
* **iohost:** add the history activity printer ([#112](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/112)) ([233e26e](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/233e26e164edd6f289bddfb6331277dd06a49d7d))
* **iohost:** add the Host interface and message types ([#108](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/108)) ([8882a12](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/8882a127756b69e9938af1f7a4c75678ff4a8f30))
* **iohost:** add the progress bar printer ([#113](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/113)) ([fc148cd](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/fc148cdfad75e8ffe4c25ef87a7f396e3cd03785))
* **iohost:** generate the message codes from upstream's registry ([#109](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/109)) ([1ef39c8](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1ef39c85ebfb9884bc4a3741c88bbef70100f0cf))
* **toolkit:** accept context-provider plugins ([#191](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/191)) ([f0cb3cb](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/f0cb3cb11570253805954db1e8a161aa8b83df68))
* **toolkit:** add a CloudFormation model to the AWS fake ([#150](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/150)) ([10f5de1](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/10f5de12aa707dbc524e3b828cbf136d4f453b7e))
* **toolkit:** add AWS retries, user agent and SDK call traces ([#133](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/133)) ([a539e7d](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/a539e7d29a4ea1abe26f0e31694ebabd11966ca4))
* **toolkit:** add per-environment AWS credentials and role assumption ([#135](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/135)) ([723cad5](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/723cad563efab55fb2ee807fed0d24d453c6058d))
* **toolkit:** add the AWS base configuration ([#132](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/132)) ([369304d](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/369304d892f3197db27fbcd1d1d2148f276e63c7))
* **toolkit:** add the cloud assembly directory lock ([#122](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/122)) ([3e26180](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/3e261803677240d2a8405f6bfbcba0bc0d33d2f0))
* **toolkit:** add the CloudFormation template value model ([#142](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/142)) ([5995eab](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/5995eabbd04f8b88ebba38ddd1767e7740b1aea1))
* **toolkit:** add the context lookup loop and provider dispatch ([#127](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/127)) ([6ea4ab2](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/6ea4ab22e9e45c6f31bf6be10612f480c77bbcd1))
* **toolkit:** add the context stores ([#123](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/123)) ([f5c916e](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/f5c916e2aa911ffa0432a0bfde1782c3bf6a0338))
* **toolkit:** add the FromAssemblyBuilder source ([#128](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/128)) ([48d6602](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/48d6602d34e0fe0ab327147a5bb6d76e8676aaff))
* **toolkit:** add the FromAssemblyDirectory source ([#125](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/125)) ([beb8f8a](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/beb8f8ab4193a75eb0605fa68e3a3e78aaab8919))
* **toolkit:** add the FromCdkApp source ([#126](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/126)) ([0f3d565](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/0f3d565c95ee5ec72a53bdbd5a441e74ae1ebaf7))
* **toolkit:** add the remaining context providers ([#131](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/131)) ([83fd3e2](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/83fd3e201689db1f402298e313413c12d9840f82))
* **toolkit:** add the SSM, AZ, VPC, AMI and hosted zone context providers ([#129](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/129)) ([b414a5b](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/b414a5bacaa9a3fcd0c1c609c4ee776b79cab91a))
* **toolkit:** add the Synth and List actions ([#139](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/139)) ([3b27ee6](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/3b27ee6d4ef573094805bbb19f065410f622faf1))
* **toolkit:** add the Toolkit type and its options ([#138](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/138)) ([e38c56f](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/e38c56f45795ba9843939bcf4d918574b5eed447))
* **toolkit:** apply the bootstrap permissions boundary to all roles ([#231](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/231)) ([c49724c](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/c49724c89e8c8c9f7b1e700b236400cb38f9021a))
* **toolkit:** ask the host for MFA tokens ([#168](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/168)) ([da60ac9](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/da60ac9b7cb0ce3bccb95e79d859a1eaba1d2f5c))
* **toolkit:** bootstrap environments ([#156](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/156)) ([1f6aa0e](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1f6aa0e21b42b4e7abb9173b6619df0589ac8962))
* **toolkit:** build the template body parameter ([#153](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/153)) ([076dc0b](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/076dc0b3b98313c9354a20e94246abb1bea9478d))
* **toolkit:** deploy a stack directly ([#158](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/158)) ([14518b3](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/14518b359501562b8139a3c905973c75df058f33))
* **toolkit:** deploy a stack through a change set ([#154](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/154)) ([579b55f](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/579b55fd53f86c86b9e6c77de2c08e162398fd33))
* **toolkit:** deploy and roll back stacks ([#175](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/175)) ([5838016](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/58380168b06a117a0b5557926838209ebe40d674))
* **toolkit:** deploy with hotswap through Cloud Control ([#205](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/205)) ([7f99386](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/7f993866efad819ccf3e94163bc52c4535d54ba3))
* **toolkit:** destroy a stack ([#163](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/163)) ([14c91dd](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/14c91dd221b3489f7df25f1600a3f9670621cdcd))
* **toolkit:** destroy stacks ([#165](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/165)) ([23bd086](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/23bd0864ec5dd22146dd773474cb1d797b772104))
* **toolkit:** detect drift ([#179](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/179)) ([1e4862c](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1e4862cbc94e5ab2bde72603af25789f2db63459))
* **toolkit:** detect moved and renamed resources ([#202](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/202)) ([ec5e870](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/ec5e8708d4b1ece7452daeadacd615071e2f02c2))
* **toolkit:** diagnose failed deployments and change sets ([#151](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/151)) ([5524af7](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/5524af7c66e1c0f6ccae90a1cff58dd92d1475f2))
* **toolkit:** diagnose stacks ([#186](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/186)) ([eb5a3c1](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/eb5a3c18ba27c53214c654889419cac3e49b5c91))
* **toolkit:** diff stacks ([#204](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/204)) ([5730078](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/57300788ae25e81fb89dda063255a8dedb40c0a3))
* **toolkit:** enforce the validation report ([#140](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/140)) ([1147932](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1147932e5f379ddffd840b303f04b268359d3a28))
* **toolkit:** explore failures in the diagnose action ([#254](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/254)) ([1f04f14](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1f04f14995d7af17640e3e6e7c7828d63b7d9959))
* **toolkit:** find and tag unused assets ([#189](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/189)) ([2fc6dec](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/2fc6dece7b164944a836c628fe6249f7620385cc))
* **toolkit:** force continued rollbacks and guard express replacements ([#237](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/237)) ([bd4b27d](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/bd4b27daa7269788e3b9b4b58f127376d29bac0e))
* **toolkit:** investigate ECS services and custom resources on failure ([#251](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/251)) ([a04837d](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/a04837db3a5a480e89be43bbf0f959a59bcd8d2b))
* **toolkit:** look into CloudTrail when diagnosing a failure ([#253](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/253)) ([12c1660](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/12c16602545d9b240b994899cff61e62e8ca7a3f))
* **toolkit:** look up deployed stacks and their nested templates ([#144](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/144)) ([744bd25](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/744bd25d4ec695687c14ed9960a2bc8dc5b21e48))
* **toolkit:** mark moved resources in the diff ([#259](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/259)) ([9e03051](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/9e0305108dfcfedb482410d06415f8699aace332))
* **toolkit:** orphan resources ([#194](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/194)) ([43ff2ab](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/43ff2ab851999d894b5250e16453aa10260eda74))
* **toolkit:** poll stack events and monitor stack activity ([#147](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/147)) ([2b2fa27](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/2b2fa2760255ec0aab191fbbda15e78a89a6c363))
* **toolkit:** publish assets ([#183](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/183)) ([5c60716](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/5c6071646bd03635381c49186afb41f0f1573331))
* **toolkit:** publish assets when deploying ([#184](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/184)) ([958ec93](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/958ec93a84d886d0a85bee52c4ce12dcd7855511))
* **toolkit:** read and write templates as YAML ([#143](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/143)) ([1c34a1d](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1c34a1d1828a0926fddebd0cac11b47a0dd53b34))
* **toolkit:** read the toolkit stack and check bootstrap versions ([#146](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/146)) ([c03cf1a](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/c03cf1a8a317ef23572d900cd1b0122104c90855))
* **toolkit:** record bootstrap versions for notices ([#255](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/255)) ([406e17a](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/406e17acb53faa55f6e71cda00abd41571ec8910))
* **toolkit:** report destructive changes in the stack diff ([#234](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/234)) ([a63b98b](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/a63b98b6e0793a9672d86267f9f6f2e56eec6d4c))
* **toolkit:** report feature flags ([#185](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/185)) ([5876ef1](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/5876ef129b500559f1c2a291e0e787e822d1c816))
* **toolkit:** resolve stack parameters, tags and notification ARNs ([#148](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/148)) ([638d206](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/638d20616ad8bbc679439d56b5ce50cded20278c))
* **toolkit:** roll back a stack ([#160](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/160)) ([3069584](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/3069584266a40ac2461c4de045ca9558fbfebcd9))
* **toolkit:** run steps in dependency order with a work graph ([#164](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/164)) ([608acf2](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/608acf2c384c4e17af06bf815b9ed6aef3f6972f))
* **toolkit:** settle cancellation semantics ([#162](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/162)) ([a5a4bf2](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/a5a4bf20a99d642ce3ca7890b3244a22586b6a58))
* **toolkit:** show notices ([#190](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/190)) ([ec74e95](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/ec74e95754280b71232c6d58ef06854e1d824285))
* **toolkit:** show the diff in the deploy approval ([#262](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/262)) ([c733cba](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/c733cba6e778fac3574b1077b25c77bbcb560579))
* **toolkit:** skip already-published assets ([#167](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/167)) ([741b46c](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/741b46c92b7c8ecfc3e4cf4425ee3ea940644bfd))
* **toolkit:** skip deploying an unchanged stack ([#159](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/159)) ([b55565f](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/b55565f37233d52131b47611f6890f4e528a0bef))
* **toolkit:** tail CloudWatch Logs during a deployment ([#250](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/250)) ([674abe2](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/674abe2a7d1ec6e23f08f53545c497ee3cc91b79))
* **toolkit:** take credential plugins ([#169](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/169)) ([46732bc](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/46732bc8b1d5cec43963b461743ba32cb005a331))
* **toolkit:** validate stacks online ([#188](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/188)) ([0101cc0](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/0101cc051e2d0c27b25e510f9fa6074f4ee2b327))
* **toolkit:** wait for stacks to stabilize ([#145](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/145)) ([0b152f9](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/0b152f9d9537dc3e2512454365b74c595b4eb688))
* **toolkit:** write the outputs file ([#157](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/157)) ([f55dc96](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/f55dc96dfa849d826a3210e3f6b654ca24adf86e))
* **walle:** compare context lookups with the CDK CLI ([#136](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/136)) ([99be9b5](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/99be9b5ed373b35113f637def7c73d46a9f97286))
* **walle:** compare stack selection and diffs with toolkit-lib ([#203](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/203)) ([7dda698](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/7dda69845f8db0887abff8fb95f7cf839161de26))
* **walle:** report upstream releases ([#193](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/193)) ([1af09e6](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1af09e6174624f53fa5fd7061b7f94250e92fee2))


### Bug Fixes

* **cfndiff:** follow cloudformation-diff's change-set fixes in 1.44 and 1.46 ([#235](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/235)) ([243a998](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/243a9985cbf930c30861963282c2be545760af6c))
* **cloudassembly:** read a "!" after "[" as picomatch does ([#213](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/213)) ([e8917a2](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/e8917a2c94c2da6876dd6034aad884add1c51fa5))
* **fixtures:** make the cross-stack-references fixture reproducible ([#130](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/130)) ([26837e9](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/26837e98ff622adc92938fab782d952fcca3882a))
* **toolkit:** carry the small fixes of toolkit-lib 1.43 to 1.45 ([#229](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/229)) ([6129100](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/6129100eab74fe1fbadc5b36ef552596024f577c))
* **toolkit:** check every change set description against the templates ([#236](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/236)) ([af36668](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/af366683bb8ed95e9775202c233f306a8f4e893e))
* **toolkit:** evaluate hotswap templates as toolkit-lib 1.46.1 does ([#232](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/232)) ([69337fb](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/69337fbb1a7336b183285d0617363a65941d4dc2))
* **toolkit:** format validation reports as toolkit-lib 1.46.1 does ([#230](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/230)) ([1b97e52](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/1b97e529c1886f0e4b5a4444a6089593b8ad3e16))
* **toolkit:** kill a cancelled command's group until it is empty ([#223](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/223)) ([6773e75](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/6773e7513aac7d4a173e5e8a38caf3b264909966))
* **toolkit:** match node-semver 7.8.6's range parsing ([#219](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/219)) ([fb00223](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/fb0022307890894a40894f751e99afee9d5694dd))
* **toolkit:** read and write YAML as yaml 2.9.1 does ([#233](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/233)) ([a02012c](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/a02012cc8e963f767acef48cff2008199c26c6a9))
* **toolkit:** upload an oversized template before the diff's change set ([#260](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/260)) ([637442f](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/637442f70a29bf0a0ec859b46939a2dbba61314c))


### Performance Improvements

* **toolkit:** trim comparator whitespace in linear time ([#256](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/256)) ([e0bd00e](https://github.com/asteroid-computing/aws-cdk-toolkit/commit/e0bd00ec83b7613b2ef91110924d83e34ff114cd))
