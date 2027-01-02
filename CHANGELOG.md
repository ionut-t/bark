# Changelog

## [2.48.4](https://github.com/ionut-t/bark/compare/v2.48.3...v2.48.4) (2027-01-02)


### Bug Fixes

* **llm:** report refused and empty answers as errors ([#466](https://github.com/ionut-t/bark/issues/466)) ([54ab660](https://github.com/ionut-t/bark/commit/54ab66086fce312ca2228ca33aa76a3b3fb019e7))

## [2.48.3](https://github.com/ionut-t/bark/compare/v2.48.2...v2.48.3) (2027-01-01)


### Bug Fixes

* **check:** check open threads on a clean review ([#453](https://github.com/ionut-t/bark/issues/453)) ([edf437d](https://github.com/ionut-t/bark/commit/edf437d1be56f501297bb24f9c3109244d0d5595))
* **check:** include dismissed findings in review verdict revision ([#451](https://github.com/ionut-t/bark/issues/451)) ([898d834](https://github.com/ionut-t/bark/commit/898d834c5206113dfab7090de20038fb5ba100ca))
* **enclosing:** decode Python TOML lockfiles ([#460](https://github.com/ionut-t/bark/issues/460)) ([479fcb4](https://github.com/ionut-t/bark/commit/479fcb4a69ade582f67fc48152b1d82e596046ca))
* **enclosing:** decode TypeScript module paths ([#455](https://github.com/ionut-t/bark/issues/455)) ([fb6f13f](https://github.com/ionut-t/bark/commit/fb6f13f9c8715c8ab32e0b0dbeafe9f3ccafaccb))
* **enclosing:** leave out calls on package results ([#463](https://github.com/ionut-t/bark/issues/463)) ([2d1e7aa](https://github.com/ionut-t/bark/commit/2d1e7aa2e2a444fe422e0fa82066cedf9123d4e4))
* **enclosing:** leave out calls on unknown import fields ([#457](https://github.com/ionut-t/bark/issues/457)) ([ed3238c](https://github.com/ionut-t/bark/commit/ed3238c43822b08a26f53387ff231ab71477be24))
* **enclosing:** leave out Rust associated types ([#465](https://github.com/ionut-t/bark/issues/465)) ([344e03c](https://github.com/ionut-t/bark/commit/344e03c0a52a17ab66093eee8f065de17ae365de))
* **enclosing:** list only index Python packages ([#461](https://github.com/ionut-t/bark/issues/461)) ([5d0fffa](https://github.com/ionut-t/bark/commit/5d0fffa85ac2dea2862a40180eda5becefa3fbb5))
* **enclosing:** match Node builtins by full specifier ([#454](https://github.com/ionut-t/bark/issues/454)) ([b7ff5ad](https://github.com/ionut-t/bark/commit/b7ff5ade532399bf23b24b1db3813f015c197028))
* **enclosing:** reject trailing ordered JSON input ([#456](https://github.com/ionut-t/bark/issues/456)) ([fff81ad](https://github.com/ionut-t/bark/commit/fff81ad098239731f68fab7cb60e833d8ec60658))
* **enclosing:** resolve Cargo crates by source and target ([#464](https://github.com/ionut-t/bark/issues/464)) ([ddae309](https://github.com/ionut-t/bark/commit/ddae3093dc26fec3f1220820c9e2b90ef4f94e53))
* **enclosing:** resolve undeclared workspace imports ([#452](https://github.com/ionut-t/bark/issues/452)) ([cd4cbc0](https://github.com/ionut-t/bark/commit/cd4cbc055fe201c1e5b0566d6615d3d1aeaa6baf))
* **enclosing:** treat marked requirements as unknown ([#462](https://github.com/ionut-t/bark/issues/462)) ([279e976](https://github.com/ionut-t/bark/commit/279e9766e65ba7cdb1767bd19161b7255e5489f1))
* **enclosing:** type JavaScript class fields ([#459](https://github.com/ionut-t/bark/issues/459)) ([e9c1824](https://github.com/ionut-t/bark/commit/e9c18240f55802b795357e077688d2be1e309c11))
* **enclosing:** type TypeScript private fields ([#458](https://github.com/ionut-t/bark/issues/458)) ([c274a11](https://github.com/ionut-t/bark/commit/c274a11164053f20833ab33aef944be62aa0a7c5))
* **tui:** store normal mode edits in actions workflow editor ([#449](https://github.com/ionut-t/bark/issues/449)) ([958977f](https://github.com/ionut-t/bark/commit/958977f3891f19604285061b8c7599194e6f5502))

## [2.48.2](https://github.com/ionut-t/bark/compare/v2.48.1...v2.48.2) (2026-12-27)


### Bug Fixes

* **git:** resolve .bark files from repository root when in a subdirectory ([#446](https://github.com/ionut-t/bark/issues/446)) ([192f2fa](https://github.com/ionut-t/bark/commit/192f2fa0db63f456d80760d29e26d4fdb99adcc9))
* **ollama:** parse OLLAMA_HOST values without a scheme ([#447](https://github.com/ionut-t/bark/issues/447)) ([a461582](https://github.com/ionut-t/bark/commit/a461582b7a2b51a2f8cef4c9ffd42c52b722a098))
* **release:** leave out copyleft grammars, add notices ([#444](https://github.com/ionut-t/bark/issues/444)) ([d8461e2](https://github.com/ionut-t/bark/commit/d8461e2491e0097c48094b43be2ea0d4ae724daf))

## [2.48.1](https://github.com/ionut-t/bark/compare/v2.48.0...v2.48.1) (2026-12-26)


### Bug Fixes

* **check:** prevent false thread resolution from unchanged code ([#426](https://github.com/ionut-t/bark/issues/426)) ([6df0904](https://github.com/ionut-t/bark/commit/6df0904a0c781d5800f6ef55eca4ab856eaaa3ed))
* **genai:** reject incomplete Gemini responses ([#425](https://github.com/ionut-t/bark/issues/425)) ([dbf1384](https://github.com/ionut-t/bark/commit/dbf138491eb3f202ffb4a04ae37b0b9ccb180a5b))
* **git:** keep .barkignore from hiding protected paths ([#434](https://github.com/ionut-t/bark/issues/434)) ([b285026](https://github.com/ionut-t/bark/commit/b28502607f70a5b106e58fcc1f1f602125ce42c2))
* **prreview:** ignore untrusted thread resolutions ([#427](https://github.com/ionut-t/bark/issues/427)) ([63de40e](https://github.com/ionut-t/bark/commit/63de40e59a42cbbb54b75326525ddebd9b25239d))
* **prreview:** trust only Bark's own reviews ([#429](https://github.com/ionut-t/bark/issues/429)) ([7a4b591](https://github.com/ionut-t/bark/commit/7a4b59193b0cf238ace9dbbe74ead21a8e61bcfd))
* **redact:** mask a key after an escaped blank line ([#440](https://github.com/ionut-t/bark/issues/440)) ([9947b46](https://github.com/ionut-t/bark/commit/9947b46409b91bee07e139718f5d01da020acd5b))
* **redact:** mask private keys split across hunks ([#439](https://github.com/ionut-t/bark/issues/439)) ([f25a781](https://github.com/ionut-t/bark/commit/f25a781043850ca827a9b2c2f260ad81a64e2a0f))
* **redact:** mask secrets hidden by lookalike text ([#422](https://github.com/ionut-t/bark/issues/422)) ([a510e21](https://github.com/ionut-t/bark/commit/a510e2169fb7ab5f2a75d339192a886e57bece25))
* **review:** catch instructions wrapped across lines ([#437](https://github.com/ionut-t/bark/issues/437)) ([52c56cd](https://github.com/ionut-t/bark/commit/52c56cd29b7344f798a3715cab4fde2291bdff59))
* **review:** ignore a findings block quoted in a review ([#436](https://github.com/ionut-t/bark/issues/436)) ([8efc942](https://github.com/ionut-t/bark/commit/8efc942f28760f3ccf4a03dbb1d6de769d7c529c))
* **review:** keep injections from slipping past approval ([#428](https://github.com/ionut-t/bark/issues/428)) ([cbfdb28](https://github.com/ionut-t/bark/commit/cbfdb28c71731c52ef4a4ce638612f871f64c6ec))
* **review:** let earlier low findings pass approval ([#438](https://github.com/ionut-t/bark/issues/438)) ([ff3a4f4](https://github.com/ionut-t/bark/commit/ff3a4f4903b9d0bba3577fb68d8bc87044e5ed08))
* **review:** limit a secret's dismissal to that secret ([#435](https://github.com/ionut-t/bark/issues/435)) ([5673da9](https://github.com/ionut-t/bark/commit/5673da94e367967b070120804c363bb5bf0008b4))
* **templates:** start reviews only from review labels ([#433](https://github.com/ionut-t/bark/issues/433)) ([7879af1](https://github.com/ionut-t/bark/commit/7879af139270e3e2c9fe5550bc4df1c80425f4d0))
* **tui:** handle key events correctly during asset list filtering ([#430](https://github.com/ionut-t/bark/issues/430)) ([39911d1](https://github.com/ionut-t/bark/commit/39911d1574a3a259b72abd187378cdfe04e41135))
* **tui:** isolate prompt preview and guard hidden editor keys ([#431](https://github.com/ionut-t/bark/issues/431)) ([11b54f9](https://github.com/ionut-t/bark/commit/11b54f94366f1e4d5ea4e5f37285089fc25f1e78))

## [2.48.0](https://github.com/ionut-t/bark/compare/v2.47.0...v2.48.0) (2026-12-24)


### Features

* **config:** deprecate max_diff_tokens for max_prompt_tokens ([#399](https://github.com/ionut-t/bark/issues/399)) ([97d08dd](https://github.com/ionut-t/bark/commit/97d08dde692c191e3b289fac048aaa7eb653194f))
* **config:** drop the llm_ prefix from config keys ([#416](https://github.com/ionut-t/bark/issues/416)) ([1aa4129](https://github.com/ionut-t/bark/commit/1aa4129e37772361d47f1ebebcd698f557fde5f9))
* **git:** keep smaller files after one that doesn't fit the diff limit ([#397](https://github.com/ionut-t/bark/issues/397)) ([64b099d](https://github.com/ionut-t/bark/commit/64b099df34591a87f442da85fa152d0c4812068d))
* **prices:** enable OpenRouter cost estimates for dry runs ([#392](https://github.com/ionut-t/bark/issues/392)) ([d2dfab5](https://github.com/ionut-t/bark/commit/d2dfab5b68cee86f5865a933d8cc42ee2a3a119f))
* **prompt:** add bark prompt, a review prompt for coding agents ([#394](https://github.com/ionut-t/bark/issues/394)) ([6177d19](https://github.com/ionut-t/bark/commit/6177d19b27230bced8f42b75d87d9dc6747c74cf))
* **review:** add max_prompt_tokens, a limit on the whole prompt ([#398](https://github.com/ionut-t/bark/issues/398)) ([701e1b9](https://github.com/ionut-t/bark/commit/701e1b9f79cf369b12e3d2b09e912ed2d2443f82))
* **review:** reply on earlier threads for repeats ([#403](https://github.com/ionut-t/bark/issues/403)) ([528b579](https://github.com/ionut-t/bark/commit/528b5798db59a9d1d9750789868590904177b98d))
* **tui:** remove commit generation keys and logic from review view ([#402](https://github.com/ionut-t/bark/issues/402)) ([fc69fb2](https://github.com/ionut-t/bark/commit/fc69fb29c4e2cd4a45cd4846d2c31284ef1c5d3d))


### Bug Fixes

* **enclosing:** parse pnpm-lock.yaml with yaml/v3 ([#415](https://github.com/ionut-t/bark/issues/415)) ([86a3c2f](https://github.com/ionut-t/bark/commit/86a3c2ff5776e661621fd28cb67ce9994470c292))
* **enclosing:** read every file of a diff, hunk or not ([#391](https://github.com/ionut-t/bark/issues/391)) ([bb60d5a](https://github.com/ionut-t/bark/commit/bb60d5a51da585d0ec3924b3dd1c763ba248d546))
* **enclosing:** resolve Rust caller paths and keep proven callers ([#389](https://github.com/ionut-t/bark/issues/389)) ([e72103e](https://github.com/ionut-t/bark/commit/e72103e06babb287814a47877a433983ff13a73d))
* **enclosing:** resolve TypeScript member calls through imports ([#400](https://github.com/ionut-t/bark/issues/400)) ([1ef28a1](https://github.com/ionut-t/bark/commit/1ef28a1998343328a386b7528ae7b683a67f5b89))
* **enclosing:** treat multi-binding declarations as top-level ([#404](https://github.com/ionut-t/bark/issues/404)) ([dcf9bd0](https://github.com/ionut-t/bark/commit/dcf9bd041a511abd2f80bbd50f46ab2150dedcb2))
* **git:** preserve modification time when copying index ([#396](https://github.com/ionut-t/bark/issues/396)) ([d15ae38](https://github.com/ionut-t/bark/commit/d15ae3874fdccaf3814980466fbcd2636f740651))
* **git:** support copy operations in section path resolution ([#410](https://github.com/ionut-t/bark/issues/410)) ([8e04495](https://github.com/ionut-t/bark/commit/8e044955c00699eae465ea874719af41904eddc6))
* **llm:** infer OpenRouter for ~vendor aliases and :tee models ([#393](https://github.com/ionut-t/bark/issues/393)) ([29bba11](https://github.com/ionut-t/bark/commit/29bba11a08d744d4ac5fc28fe231d0bbb1121e75))
* **review:** find secrets past the diff limit ([#395](https://github.com/ionut-t/bark/issues/395)) ([c0c7df2](https://github.com/ionut-t/bark/commit/c0c7df2edd6fb627ba1243064dab7279e3a22c40))
* **utils:** restrict code fence line normalisation to diff blocks ([#405](https://github.com/ionut-t/bark/issues/405)) ([7a799f4](https://github.com/ionut-t/bark/commit/7a799f48327d4ff9f2b09df894a6ee7c16663b82))

## [2.47.0](https://github.com/ionut-t/bark/compare/v2.46.0...v2.47.0) (2026-12-20)


### Features

* **ci:** add automatic Rust crate fetching to review action ([#352](https://github.com/ionut-t/bark/issues/352)) ([62f059b](https://github.com/ionut-t/bark/commit/62f059b642948dd11d5737563381218eec173d16))
* **enclosing:** add Rust library code lookup and parsing ([#350](https://github.com/ionut-t/bark/issues/350)) ([3032909](https://github.com/ionut-t/bark/commit/3032909d905630a1cfe520fcb8a33326c9071efb))
* **enclosing:** improve Rust inline module handling and Cargo glob matching ([#348](https://github.com/ionut-t/bark/issues/348)) ([75eaf80](https://github.com/ionut-t/bark/commit/75eaf80ba0c13fe3ca569689e8735acea74b8a8d))


### Bug Fixes

* **enclosing:** match Rust method calls only through the receiver's type ([#365](https://github.com/ionut-t/bark/issues/365)) ([75467bd](https://github.com/ionut-t/bark/commit/75467bdee4a85d81ad782e2f0735d32d0c122a0d))
* **enclosing:** resolve Rust re-exports from a module of the same name ([#362](https://github.com/ionut-t/bark/issues/362)) ([4972a39](https://github.com/ionut-t/bark/commit/4972a39d3906d483cc577f212de2da1df290bf4c))
* **enclosing:** type Rust method receivers that read a struct field ([#366](https://github.com/ionut-t/bark/issues/366)) ([91b952a](https://github.com/ionut-t/bark/commit/91b952a058197efe7a2823b1118bf535a0b79cdc))
* **git:** add notes for ignored files in non-empty diffs ([#355](https://github.com/ionut-t/bark/issues/355)) ([b13ea3f](https://github.com/ionut-t/bark/commit/b13ea3fb9e4ac1fba80265647d579e9b1977540f))
* **git:** don't print unsafe file names in ignored-only messages ([#367](https://github.com/ionut-t/bark/issues/367)) ([d4a80ce](https://github.com/ionut-t/bark/commit/d4a80ced7608afa7262e56ec1c7be2abdd4614c8)), closes [#356](https://github.com/ionut-t/bark/issues/356)
* **git:** keep the header of a PR file renamed to an ignored name ([#368](https://github.com/ionut-t/bark/issues/368)) ([5932914](https://github.com/ionut-t/bark/commit/5932914617cd39b3eb3db3261b0a8b1e1820b17b))
* **prompt:** instruct models to review code moved in refactors ([#345](https://github.com/ionut-t/bark/issues/345)) ([62253d7](https://github.com/ionut-t/bark/commit/62253d7a5eac00715735189730524b2abfa4c11f))

## [2.46.0](https://github.com/ionut-t/bark/compare/v2.45.0...v2.46.0) (2026-12-18)


### Features

* **enclosing:** find Go related code with go/types ([#314](https://github.com/ionut-t/bark/issues/314)) ([45825b3](https://github.com/ionut-t/bark/commit/45825b333e1c390cb7a1925bfe720196be593977))
* **llm:** add OpenRouter provider support ([#338](https://github.com/ionut-t/bark/issues/338)) ([86b065c](https://github.com/ionut-t/bark/commit/86b065c6ad8ffbc200f64b7f5ecf380cb5028f09))
* **llm:** add support for reasoning tokens and summaries ([#341](https://github.com/ionut-t/bark/issues/341)) ([f745722](https://github.com/ionut-t/bark/commit/f745722e098673ff9957f24886417c5eb3099991))
* **prices:** add prompt-cache usage tracking and reporting ([#330](https://github.com/ionut-t/bark/issues/330)) ([579a4d9](https://github.com/ionut-t/bark/commit/579a4d92abdcdcb6ddee2fb23b5596bbf1dfbc9b)), closes [#322](https://github.com/ionut-t/bark/issues/322)


### Bug Fixes

* **check:** judge repeats before escalating them, and two context fixes ([#320](https://github.com/ionut-t/bark/issues/320)) ([62a345a](https://github.com/ionut-t/bark/commit/62a345ad7571731760f97b788e3d01dcc9abb532))
* **check:** keep findings about wrongly recorded metrics, analytics and logs ([#316](https://github.com/ionut-t/bark/issues/316)) ([01ec589](https://github.com/ionut-t/bark/commit/01ec589effcd55420070e134e0afc83149f86658))
* **enclosing:** drop nested duplicates and prioritise production code ([#334](https://github.com/ionut-t/bark/issues/334)) ([47a9a70](https://github.com/ionut-t/bark/commit/47a9a7055092b181458871481ca0b188d4823520))
* **enclosing:** include Python decorators in enclosing context ([#335](https://github.com/ionut-t/bark/issues/335)) ([a3677c4](https://github.com/ionut-t/bark/commit/a3677c43f95c56bc59d364a2cee44ab01eb6655c)), closes [#333](https://github.com/ionut-t/bark/issues/333)
* **git:** pin review source and base commits to prevent shifting refs ([#336](https://github.com/ionut-t/bark/issues/336)) ([b203b69](https://github.com/ionut-t/bark/commit/b203b69de325e93226ab77dafdc3c242185a7001))
* **git:** set WaitDelay on all git and gh CommandContext calls ([#325](https://github.com/ionut-t/bark/issues/325)) ([408de7c](https://github.com/ionut-t/bark/commit/408de7c774f7a971401807e9af55c1a0d321594b))
* **llm:** send HTTP/2 pings on quiet model connections ([#318](https://github.com/ionut-t/bark/issues/318)) ([fecf04d](https://github.com/ionut-t/bark/commit/fecf04de983072f7ef337fe6b815e8db4063b94e))
* **ollama:** retry failed context length lookups ([#315](https://github.com/ionut-t/bark/issues/315)) ([e4d59b4](https://github.com/ionut-t/bark/commit/e4d59b40708a0176cc46161000c4f154c74ae940))
* **openai:** use explicit prompt cache breakpoints on GPT-5.6+ ([#317](https://github.com/ionut-t/bark/issues/317)) ([4e8001a](https://github.com/ionut-t/bark/commit/4e8001abeaa8805bb6af5d4d5a35f9fdcc0a5fbf))
* **openrouter:** support prompt caching and error unwrapping for OpenAI models ([#342](https://github.com/ionut-t/bark/issues/342)) ([dc60491](https://github.com/ionut-t/bark/commit/dc60491a4901bc2e34813ce2ddc748be6b818d3b))
* **redact:** update prompt note for masked secret placeholders ([#328](https://github.com/ionut-t/bark/issues/328)) ([b7227a4](https://github.com/ionut-t/bark/commit/b7227a46f29b80cd069b980a81b7be80a1bd3252))
* **related:** let an override hide its supertypes past an ambiguous one ([#307](https://github.com/ionut-t/bark/issues/307)) ([74bbc7f](https://github.com/ionut-t/bark/commit/74bbc7fc4bff7123f6f59c549f2ab91e7289e2e4))
* **review:** apply min_severity after the check, and rewrite the verdict to match ([#321](https://github.com/ionut-t/bark/issues/321)) ([4a2bc76](https://github.com/ionut-t/bark/commit/4a2bc76da8d1c3ec2f04b530d7d9e212d1b8fce2))
* **review:** Go version note per module, covering relaxed rules ([#324](https://github.com/ionut-t/bark/issues/324)) ([f8957a2](https://github.com/ionut-t/bark/commit/f8957a28872af4deeb69f0ca704570c8aefc50ac))
* **threads:** fetch missing commits from origin on demand ([#327](https://github.com/ionut-t/bark/issues/327)) ([d6294d5](https://github.com/ionut-t/bark/commit/d6294d5ae3edc087eccebc1c68b3500c123fd463))
* **usage:** time check and rewrite calls in TUI and plain mode ([#343](https://github.com/ionut-t/bark/issues/343)) ([4256026](https://github.com/ionut-t/bark/commit/425602641cbb9477e75e61b79fa83c1f1076e45e))

## [2.45.0](https://github.com/ionut-t/bark/compare/v2.44.2...v2.45.0) (2026-12-15)


### Features

* **enclosing:** show Go library code from the module cache ([#265](https://github.com/ionut-t/bark/issues/265)) ([689810c](https://github.com/ionut-t/bark/commit/689810c6c9b82b855864b97a58067ac3515fb63e))
* **enclosing:** show TypeScript and Python library code ([#268](https://github.com/ionut-t/bark/issues/268)) ([306e5c7](https://github.com/ionut-t/bark/commit/306e5c7049442cde9f71d7e154df6f0dc8f27eba))
* **review:** loosen reporting guidance when check is enabled ([#269](https://github.com/ionut-t/bark/issues/269)) ([90990cf](https://github.com/ionut-t/bark/commit/90990cfe18ca3f6fad078faa66daa1b68130e608))


### Bug Fixes

* **actions:** fetch yarn packages per project and refine wheel selection ([#275](https://github.com/ionut-t/bark/issues/275)) ([80ec667](https://github.com/ionut-t/bark/commit/80ec6678dc78df7ff5e02f60a57745d6b4aa9b29))
* **actions:** harden library package installation script ([#276](https://github.com/ionut-t/bark/issues/276)) ([4c832e0](https://github.com/ionut-t/bark/commit/4c832e03b89db0400fb2b1d19a27c50ced8b7b3c))
* **actions:** harden package install isolation and unpack limits ([#274](https://github.com/ionut-t/bark/issues/274)) ([01eab34](https://github.com/ionut-t/bark/commit/01eab34a750b138ac08aac05a18745742445ebf0))
* **anthropic:** give every call room for thinking and the answer ([#284](https://github.com/ionut-t/bark/issues/284)) ([c3462b5](https://github.com/ionut-t/bark/commit/c3462b51e11f8484b2f1409d6181aa34e4f05336))
* **check:** don't send files the diff adds whole twice ([#282](https://github.com/ionut-t/bark/issues/282)) ([4da52b1](https://github.com/ionut-t/bark/commit/4da52b1498113fe1483b89aceddd9541997a6a3e))
* **check:** parse verdicts returned as JSON arrays ([#267](https://github.com/ionut-t/bark/issues/267)) ([8ce66ec](https://github.com/ionut-t/bark/commit/8ce66eca133ac9d7754d093b569af68e76a64fdd))
* **check:** read the review's prompt from OpenAI's prompt cache ([#283](https://github.com/ionut-t/bark/issues/283)) ([5295380](https://github.com/ionut-t/bark/commit/5295380c63bffed0a714518baf734a00f8971781))
* **check:** resolve threads fixed by trimming the start or end of a line ([#297](https://github.com/ionut-t/bark/issues/297)) ([937f03b](https://github.com/ionut-t/bark/commit/937f03b6d5bf3f1587f95705909c8f7a8df0c40f))
* **config:** drop the default model ([#298](https://github.com/ionut-t/bark/issues/298)) ([30dd4b0](https://github.com/ionut-t/bark/commit/30dd4b09fb3721ed2d83b128655617b1bda308bc))
* **enclosing:** correct TS default export and Python overload handling ([#273](https://github.com/ionut-t/bark/issues/273)) ([a569aa9](https://github.com/ionut-t/bark/commit/a569aa997c793fed0aae69f2bf86255fe930b853))
* **enclosing:** count only real JS calls and renders as callers ([#279](https://github.com/ionut-t/bark/issues/279)) ([76e80db](https://github.com/ionut-t/bark/commit/76e80dbd7b68ca4c5fdf1eabbf4aee18927a2404))
* **enclosing:** read JavaScript class bases without an extends_clause ([#281](https://github.com/ionut-t/bark/issues/281)) ([efdee60](https://github.com/ionut-t/bark/commit/efdee601885df01b669b7c35833f0d019553bd69))
* **enclosing:** resolve package pins by install path and env metadata ([#272](https://github.com/ionut-t/bark/issues/272)) ([fa1a8f9](https://github.com/ionut-t/bark/commit/fa1a8f9cee3e5000324f13ddf84a18f8c33ef012))
* **enclosing:** strip docs of every package a change may re-pin ([#271](https://github.com/ionut-t/bark/issues/271)) ([871cb6d](https://github.com/ionut-t/bark/commit/871cb6d72e32bf1761bd135131ea83aeb40f882e))
* **enclosing:** support Unicode identifiers and escaped JS names ([#277](https://github.com/ionut-t/bark/issues/277)) ([b2dac48](https://github.com/ionut-t/bark/commit/b2dac48a4175e9d6f6421fab86049e3731211fd1))
* **enclosing:** treat a Python field as unknown when an assignment can't be resolved ([#280](https://github.com/ionut-t/bark/issues/280)) ([304a89f](https://github.com/ionut-t/bark/commit/304a89f4ece27923d5b45eb35ea52410fb236569))
* **enclosing:** type Go aliases, new(T) and one-letter receiver types ([#278](https://github.com/ionut-t/bark/issues/278)) ([05bd325](https://github.com/ionut-t/bark/commit/05bd325cf9353977b0e7fb9cc2a371c226ace123))
* **prompt:** don't take claims the change makes about itself as facts ([#295](https://github.com/ionut-t/bark/issues/295)) ([5bdae3f](https://github.com/ionut-t/bark/commit/5bdae3f7048eb9a2b0bdd34513092af7949024ea))
* **review:** review the --hash commit in the TUI ([#293](https://github.com/ionut-t/bark/issues/293)) ([1995b97](https://github.com/ionut-t/bark/commit/1995b975c790f52c4751bd1942adc962e103f18e))
* **timeout:** give reviews 10 minutes and text calls 3 everywhere ([#285](https://github.com/ionut-t/bark/issues/285)) ([805ec01](https://github.com/ionut-t/bark/commit/805ec0148e4305376fb32cb7865f8a8c1352578d))

## [2.44.2](https://github.com/ionut-t/bark/compare/v2.44.1...v2.44.2) (2026-12-11)


### Bug Fixes

* **check:** include review instructions in automated checks ([#259](https://github.com/ionut-t/bark/issues/259)) ([da4ca7a](https://github.com/ionut-t/bark/commit/da4ca7ab431a330d226c9ea59804569fe4b78534))
* **check:** post repeats raised at a higher severity ([#254](https://github.com/ionut-t/bark/issues/254)) ([d3e3cf6](https://github.com/ionut-t/bark/commit/d3e3cf619c8d4c704e8cd52b62c659368eac104f))
* **check:** recognise thread fixes implemented in distant helpers ([#253](https://github.com/ionut-t/bark/issues/253)) ([644cbb6](https://github.com/ionut-t/bark/commit/644cbb68b7d32262da94ac77d0ba49513845aaa9))
* **ci:** skip actions when API key is missing for forks and dependabot ([#260](https://github.com/ionut-t/bark/issues/260)) ([1876489](https://github.com/ionut-t/bark/commit/18764894ecb00d6fc76505854c6e3a1a89befbb7))
* **cmd:** reject unexpected positional arguments ([#255](https://github.com/ionut-t/bark/issues/255)) ([02014e9](https://github.com/ionut-t/bark/commit/02014e91817d5ea9a83ef4b10e91c0e3320215e1))
* **enclosing:** exclude external package imports from callers ([#264](https://github.com/ionut-t/bark/issues/264)) ([c7b6723](https://github.com/ionut-t/bark/commit/c7b6723513a9d1eba945831d3d76725d53671c71))
* **enclosing:** find more callers and definitions ([#251](https://github.com/ionut-t/bark/issues/251)) ([2bf8c74](https://github.com/ionut-t/bark/commit/2bf8c74b129529f640d9239ccd7a19e8c90d1c4b))
* **enclosing:** handle python del in local caller detection ([#261](https://github.com/ionut-t/bark/issues/261)) ([74ba5bb](https://github.com/ionut-t/bark/commit/74ba5bb21a6b623c4ff589cc5e902fef72a76dd5))
* **enclosing:** stop showing unrelated related context and share caller slots fairly ([#262](https://github.com/ionut-t/bark/issues/262)) ([7aa9487](https://github.com/ionut-t/bark/commit/7aa9487bb349b93ecf75b89593d128bc3207d086))
* **findings:** ignore trailing backticks after JSON objects ([#257](https://github.com/ionut-t/bark/issues/257)) ([c4dafe7](https://github.com/ionut-t/bark/commit/c4dafe71b6129114122b3be3e1199052c57a8a85))
* **review:** use original severity for repeats and skip redundant reviews ([#256](https://github.com/ionut-t/bark/issues/256)) ([748053f](https://github.com/ionut-t/bark/commit/748053fddb32b63065d894a6b0397d0e55d9e5fd))

## [2.44.1](https://github.com/ionut-t/bark/compare/v2.44.0...v2.44.1) (2026-12-09)


### Bug Fixes

* **enclosing:** dedup callers before the 4-caller cap ([#242](https://github.com/ionut-t/bark/issues/242)) ([15275e5](https://github.com/ionut-t/bark/commit/15275e5bd2d0d703bb317720fe832c99123e9401))
* **enclosing:** distinguish same-named classes in different modules ([#247](https://github.com/ionut-t/bark/issues/247)) ([ec40895](https://github.com/ionut-t/bark/commit/ec4089581ee80f1edbdc0a927e6aa70ef8a756e4))
* **enclosing:** exclude comments and strings from caller detection ([#236](https://github.com/ionut-t/bark/issues/236)) ([78b10fd](https://github.com/ionut-t/bark/commit/78b10fd1dc368be4a426ab53603775766cd1f3a5))
* **enclosing:** exclude Python method calls from top-level function matches ([#246](https://github.com/ionut-t/bark/issues/246)) ([4eab5c2](https://github.com/ionut-t/bark/commit/4eab5c29c1cc48e67a29b7c49841ac3afeb2d78e))
* **enclosing:** ignore deletions occurring immediately above declarations ([#245](https://github.com/ionut-t/bark/issues/245)) ([6a66d0a](https://github.com/ionut-t/bark/commit/6a66d0a90d4c3a29b7b639065bcb9ad7d773cbd9))
* **enclosing:** refine caller resolution and sorting for high call site counts ([#238](https://github.com/ionut-t/bark/issues/238)) ([7ef8a83](https://github.com/ionut-t/bark/commit/7ef8a83e0fb9051df5f95ea9a4712ef492ab327f))
* **enclosing:** refine TypeScript member reachability and dynamic import resolution ([#244](https://github.com/ionut-t/bark/issues/244)) ([945069c](https://github.com/ionut-t/bark/commit/945069cf87c11dd656a56269a6aa7a17ee434dbc))
* **enclosing:** resolve qualified built-in names via imports ([#249](https://github.com/ionut-t/bark/issues/249)) ([b40ae33](https://github.com/ionut-t/bark/commit/b40ae33db075487f98b233c2c1d990e50dca614a))
* **enclosing:** restrict local function callers to defining scope ([#241](https://github.com/ionut-t/bark/issues/241)) ([5893c34](https://github.com/ionut-t/bark/commit/5893c34f00687d50b2139171552d2790e9166346))
* **enclosing:** support method callers on continuation lines ([#243](https://github.com/ionut-t/bark/issues/243)) ([6c3f08a](https://github.com/ionut-t/bark/commit/6c3f08afc66d735ea5bab6a8d129dae65fc103cf))
* **python:** resolve imports within function scopes ([#248](https://github.com/ionut-t/bark/issues/248)) ([0c6b2f6](https://github.com/ionut-t/bark/commit/0c6b2f6dcea43f5b124c61c405d697b870dbaf44))
* **ts:** handle imported functions passed as values ([#250](https://github.com/ionut-t/bark/issues/250)) ([1dd4042](https://github.com/ionut-t/bark/commit/1dd4042f8c31858ab19b958cfa0648d3c78da1aa))
* **ts:** resolve workspace packages and handle large barrels ([#240](https://github.com/ionut-t/bark/issues/240)) ([fb0c6f9](https://github.com/ionut-t/bark/commit/fb0c6f958424c73e74cb9be78a5bff76f84dc02c))


### Performance Improvements

* **git:** optimise file reads using git cat-file --batch ([#239](https://github.com/ionut-t/bark/issues/239)) ([94bce0c](https://github.com/ionut-t/bark/commit/94bce0cb36cd2467fe828baba76c6592aea1cc5d))

## [2.44.0](https://github.com/ionut-t/bark/compare/v2.43.0...v2.44.0) (2026-12-06)


### Features

* **review:** add reviewer name to heading and model to footer ([#231](https://github.com/ionut-t/bark/issues/231)) ([3ab4b51](https://github.com/ionut-t/bark/commit/3ab4b514d5f1214ebc60dd0c3a9a8dbfb0501b18))


### Bug Fixes

* **enclosing:** refine identification of related caller sites ([#235](https://github.com/ionut-t/bark/issues/235)) ([5be9e20](https://github.com/ionut-t/bark/commit/5be9e20478cb22a29b4e9100584ea223391d52b8))
* **enclosing:** resolve receiver types to refine method call matching ([#229](https://github.com/ionut-t/bark/issues/229)) ([18c853a](https://github.com/ionut-t/bark/commit/18c853a98246be10fd0773b589baa869c07c6fef))
* **instructions:** prioritise exact matches in name lookup ([#234](https://github.com/ionut-t/bark/issues/234)) ([75a0f15](https://github.com/ionut-t/bark/commit/75a0f15200edcbb824be0ab80f86aea9c105fcf9))
* **prompt:** move tool-generated notes to system prompt ([#232](https://github.com/ionut-t/bark/issues/232)) ([49c7827](https://github.com/ionut-t/bark/commit/49c7827d16176367a6db44ddf92749c57f90d77e))
* **review:** check open threads whose fix landed outside the commented lines ([#233](https://github.com/ionut-t/bark/issues/233)) ([41b21a7](https://github.com/ionut-t/bark/commit/41b21a7f5f7763f25245cfdb19e7f47e375d9f3b))

## [2.43.0](https://github.com/ionut-t/bark/compare/v2.42.0...v2.43.0) (2026-12-02)


### Features

* **actions:** infer LLM provider from model name ([#223](https://github.com/ionut-t/bark/issues/223)) ([e2e403d](https://github.com/ionut-t/bark/commit/e2e403df735e64f8dc71266bd09226780a8ba364))
* **reviewers:** give Billy Butcher his catchphrases and a filthier mouth ([#227](https://github.com/ionut-t/bark/issues/227)) ([dc05635](https://github.com/ionut-t/bark/commit/dc05635da8a729b06d51ee983a04e2daeb0fcc07))


### Bug Fixes

* **commit:** report ignored files when diff is empty ([#225](https://github.com/ionut-t/bark/issues/225)) ([8aa4436](https://github.com/ionut-t/bark/commit/8aa4436f699298e84217cf53401501d0cdfccaa0))
* **plain:** fail review when PR modifies Bark settings ([#226](https://github.com/ionut-t/bark/issues/226)) ([8df082e](https://github.com/ionut-t/bark/commit/8df082e0abb92c47de53f401bd2c66c720bc3d83))
* **scaffold:** grant contents write permission to review actions ([#228](https://github.com/ionut-t/bark/issues/228)) ([943d21e](https://github.com/ionut-t/bark/commit/943d21efcc1d52c94f5f8ec7bfd265479bb5d847))

## [2.42.0](https://github.com/ionut-t/bark/compare/v2.41.0...v2.42.0) (2026-11-30)


### Features

* **reviewers:** add action hero personas ([#219](https://github.com/ionut-t/bark/issues/219)) ([605b850](https://github.com/ionut-t/bark/commit/605b850daaba7a56737a48d4c25f4defb0969d90))

## [2.41.0](https://github.com/ionut-t/bark/compare/v2.40.1...v2.41.0) (2026-11-29)


### Features

* **redact:** integrate Betterleaks for improved secret masking ([#211](https://github.com/ionut-t/bark/issues/211)) ([ca99fd1](https://github.com/ionut-t/bark/commit/ca99fd14bd3e047317827d5915dde36cbc10a6da))
* **review:** add json output format ([#209](https://github.com/ionut-t/bark/issues/209)) ([03934ba](https://github.com/ionut-t/bark/commit/03934baef9a33a81122dc134cfc1bc7ce493fc2d))
* **review:** support pull requests from other repositories ([#215](https://github.com/ionut-t/bark/issues/215)) ([9cf795a](https://github.com/ionut-t/bark/commit/9cf795a7a6c96257236bcb47f2fd75f661dc93e2))


### Bug Fixes

* **check:** say when a verdict line can't be read ([#216](https://github.com/ionut-t/bark/issues/216)) ([4c6ab7d](https://github.com/ionut-t/bark/commit/4c6ab7d402ffcee4770f609abf275b5e782a666f))
* **git:** ensure line map works in subdirectories and with literal paths ([#217](https://github.com/ionut-t/bark/issues/217)) ([4ef73d7](https://github.com/ionut-t/bark/commit/4ef73d70d5b18a2f080e37cdae31e2b444cdac37))
* **review:** prevent prompt injection from influencing approvals ([#214](https://github.com/ionut-t/bark/issues/214)) ([27ed81d](https://github.com/ionut-t/bark/commit/27ed81dd311b3b305bc9b72fc4f0eaecb9b9cc37))
* **tui:** implement goeditor write function for file saving ([#212](https://github.com/ionut-t/bark/issues/212)) ([925e591](https://github.com/ionut-t/bark/commit/925e5919d2530e47dc6b25d4ad44fbd0a888b160))
* **tui:** prevent crash when applying styles to uninitialised models ([#218](https://github.com/ionut-t/bark/issues/218)) ([1e85040](https://github.com/ionut-t/bark/commit/1e85040b54f82b4f63c778e900d2ce9661100417))

## [2.40.1](https://github.com/ionut-t/bark/compare/v2.40.0...v2.40.1) (2026-11-27)


### Bug Fixes

* **ci:** allow disabling with-context in bark-review ([#205](https://github.com/ionut-t/bark/issues/205)) ([2475c51](https://github.com/ionut-t/bark/commit/2475c5165e8a2e3188234110b9bfbf78bf7dc123))
* **review:** resolve preferred reviewers by name only ([#207](https://github.com/ionut-t/bark/issues/207)) ([03aea5b](https://github.com/ionut-t/bark/commit/03aea5b6d5fecc6123addf481d824e54d74c30ce))

## [2.40.0](https://github.com/ionut-t/bark/compare/v2.39.1...v2.40.0) (2026-11-27)


### Features

* **enclosing:** prioritise densest declarations when capping diff context ([#200](https://github.com/ionut-t/bark/issues/200)) ([d0c307b](https://github.com/ionut-t/bark/commit/d0c307ba74bafa443371cbd1da592ed847fa984e))
* **enclosing:** report dropped declarations exceeding line cap ([#198](https://github.com/ionut-t/bark/issues/198)) ([948501f](https://github.com/ionut-t/bark/commit/948501f40f8e6e7c7b2be429ec1107f171180033))
* **review:** add random selection of preferred reviewers ([#202](https://github.com/ionut-t/bark/issues/202)) ([f808da3](https://github.com/ionut-t/bark/commit/f808da3dadd5a98a3db0e3d5ccf6358b883e7060))
* **review:** enable context enrichment by default ([#203](https://github.com/ionut-t/bark/issues/203)) ([393064a](https://github.com/ionut-t/bark/commit/393064af3c3029d32395a1d32f0cad5bd46cbb60))


### Bug Fixes

* **enclosing:** group labels for shared line declarations ([#201](https://github.com/ionut-t/bark/issues/201)) ([9d8c92c](https://github.com/ionut-t/bark/commit/9d8c92c444082d6e4c4389fb4049f5704d1a3b5a))

## [2.39.1](https://github.com/ionut-t/bark/compare/v2.39.0...v2.39.1) (2026-11-26)


### Bug Fixes

* **debuglog:** ensure unique filenames for same-millisecond logs ([#192](https://github.com/ionut-t/bark/issues/192)) ([43a159d](https://github.com/ionut-t/bark/commit/43a159d64347e14e7d47c565281e8345332b5f33))
* **enclosing:** filter qualified calls to imported packages ([#197](https://github.com/ionut-t/bark/issues/197)) ([6fdc707](https://github.com/ionut-t/bark/commit/6fdc70749ea7b836c483a11a4e69cd8c6d2cdcd7))


### Performance Improvements

* **enclosing:** skip declarations consisting entirely of added lines ([#196](https://github.com/ionut-t/bark/issues/196)) ([a2915d4](https://github.com/ionut-t/bark/commit/a2915d4bd7efccb31aa84d55e86c1c7b386ac39a))

## [2.39.0](https://github.com/ionut-t/bark/compare/v2.38.0...v2.39.0) (2026-11-24)


### Features

* **ci:** allow selecting reviewer via pull request label ([#189](https://github.com/ionut-t/bark/issues/189)) ([31964fe](https://github.com/ionut-t/bark/commit/31964fe6cbd478f473b7563f0ace29fb9b182a9c))
* **reviewers:** add Billy Butcher and Homelander persona prompts ([#191](https://github.com/ionut-t/bark/issues/191)) ([02cf664](https://github.com/ionut-t/bark/commit/02cf664eb0fb47ae3da4ac9edbcbbd254c57de6a))
* **reviewers:** add new fictional character personas ([#188](https://github.com/ionut-t/bark/issues/188)) ([3d465e4](https://github.com/ionut-t/bark/commit/3d465e4a632dec270ef244c36ba25f67453a156c))


### Bug Fixes

* **git:** allow reviewing changes in repositories without commits ([#187](https://github.com/ionut-t/bark/issues/187)) ([11d64ef](https://github.com/ionut-t/bark/commit/11d64eff7b83600473b288dda0664eef5938d393))
* **review:** handle changes containing only ignored files ([#183](https://github.com/ionut-t/bark/issues/183)) ([3218486](https://github.com/ionut-t/bark/commit/321848617f2130f1576eede8cbfa316561736b9f))
* **tui:** ensure consistent list sizing on window resize ([#190](https://github.com/ionut-t/bark/issues/190)) ([2424035](https://github.com/ionut-t/bark/commit/242403575920540532b8e4eac757fb59be3c660f))
* **tui:** handle empty review diffs gracefully ([#185](https://github.com/ionut-t/bark/issues/185)) ([49516e9](https://github.com/ionut-t/bark/commit/49516e91baa5be9abd0e9b15ac48e9b38fa4eb25))
* **tui:** manage staged-only flag during review selection ([#186](https://github.com/ionut-t/bark/issues/186)) ([1e61650](https://github.com/ionut-t/bark/commit/1e616502bd4a1422e41b09ee0268fcbea6d3abcb))

## [2.38.0](https://github.com/ionut-t/bark/compare/v2.37.0...v2.38.0) (2026-11-24)


### Features

* **enclosing:** implement Python module resolution for imports ([#181](https://github.com/ionut-t/bark/issues/181)) ([78d34ff](https://github.com/ionut-t/bark/commit/78d34ff6d652f583022d01ab891d76034fbd79a3))
* **review:** add dry-run mode to review prompts ([#178](https://github.com/ionut-t/bark/issues/178)) ([5351f7e](https://github.com/ionut-t/bark/commit/5351f7ef8aeaa287af69a554884914832a4f7f14))


### Bug Fixes

* **cli:** improve stdin pipe behaviour and prevent hangs ([#182](https://github.com/ionut-t/bark/issues/182)) ([bf64657](https://github.com/ionut-t/bark/commit/bf646579b947218fa530c399e5a8252781d8de02))
* **enclosing:** prefer definitions outside .barkignore when a name is ambiguous ([#180](https://github.com/ionut-t/bark/issues/180)) ([a3e7b60](https://github.com/ionut-t/bark/commit/a3e7b60547b416440a5939c56ea7f996c80e8c1c))

## [2.37.0](https://github.com/ionut-t/bark/compare/v2.36.0...v2.37.0) (2026-11-23)


### Features

* **config:** add configurable timeout for model calls ([#175](https://github.com/ionut-t/bark/issues/175)) ([0e8c1f4](https://github.com/ionut-t/bark/commit/0e8c1f402d3e37e2ed93ce5f1517e6921fd45634))


### Bug Fixes

* **enclosing:** include type definitions and resolve TS imports ([#177](https://github.com/ionut-t/bark/issues/177)) ([c85e381](https://github.com/ionut-t/bark/commit/c85e381a95f7c6b922115a952e8a3e4cdabd2939))

## [2.36.0](https://github.com/ionut-t/bark/compare/v2.35.1...v2.36.0) (2026-11-22)


### Features

* **redact:** implement secret masking and security reporting ([#169](https://github.com/ionut-t/bark/issues/169)) ([cb8bb99](https://github.com/ionut-t/bark/commit/cb8bb9998a9c75804a647415b185e8c8c4cdedcd))


### Bug Fixes

* **actions:** synchronise workflow selection and improve editor manag… ([#173](https://github.com/ionut-t/bark/issues/173)) ([5312b95](https://github.com/ionut-t/bark/commit/5312b9582e51952e27d2a2c811d188986a22f56b))
* **tui:** use pointer receivers for setSize methods ([#174](https://github.com/ionut-t/bark/issues/174)) ([f23f050](https://github.com/ionut-t/bark/commit/f23f0503ba6564b718118c9f5e103a483e652131))

## [2.35.1](https://github.com/ionut-t/bark/compare/v2.35.0...v2.35.1) (2026-11-22)


### Bug Fixes

* **check:** confine finding paths to files in the diff ([#166](https://github.com/ionut-t/bark/issues/166)) ([20f6385](https://github.com/ionut-t/bark/commit/20f6385676aeb6e2bec2a35208fa8ec7b8d0528e))
* **prreview:** use the recorded finding range for review threads ([#165](https://github.com/ionut-t/bark/issues/165)) ([3b3a3de](https://github.com/ionut-t/bark/commit/3b3a3deb9e77c8b0330bf7cefa2b231ac5394ed9))
* **review:** prevent auto-approval when configuration files change ([#163](https://github.com/ionut-t/bark/issues/163)) ([18e06a4](https://github.com/ionut-t/bark/commit/18e06a49a480a14d8cc177c503f65a972a1c69bf))

## [2.35.0](https://github.com/ionut-t/bark/compare/v2.34.1...v2.35.0) (2026-11-21)


### Features

* **ci:** harden release process and add build provenance ([#162](https://github.com/ionut-t/bark/issues/162)) ([37fd62c](https://github.com/ionut-t/bark/commit/37fd62c613559c469ce6848bf94f5464fadb90d5))


### Bug Fixes

* **check:** treat doubted findings as new instead of repeats ([#161](https://github.com/ionut-t/bark/issues/161)) ([3c7a32a](https://github.com/ionut-t/bark/commit/3c7a32a43f5e04a72c43f101d0baae1f0bac89a5))
* **enclosing:** ignore interface method signatures in caller identification ([#158](https://github.com/ionut-t/bark/issues/158)) ([3c18709](https://github.com/ionut-t/bark/commit/3c18709664c7affa5dea86f28cefbc6b738ffd05))
* **enclosing:** match Go function callers by package ([#160](https://github.com/ionut-t/bark/issues/160)) ([0f7c340](https://github.com/ionut-t/bark/commit/0f7c340b49754c92305653c30a87816fe1af1aa3))

## [2.34.1](https://github.com/ionut-t/bark/compare/v2.34.0...v2.34.1) (2026-11-21)


### Bug Fixes

* **cli:** wrap help flag descriptions to fit terminal width ([#156](https://github.com/ionut-t/bark/issues/156)) ([befc986](https://github.com/ionut-t/bark/commit/befc9862b791dbd00d83aa4d785ddfe4952944d6))

## [2.34.0](https://github.com/ionut-t/bark/compare/v2.33.0...v2.34.0) (2026-11-21)


### Features

* **review:** add automatic pull request approval support ([#154](https://github.com/ionut-t/bark/issues/154)) ([9452c95](https://github.com/ionut-t/bark/commit/9452c959dd3539668cd0ed715bc584aeb7c1b1da))
* **review:** automatically resolve fixed review threads ([#155](https://github.com/ionut-t/bark/issues/155)) ([2dd2577](https://github.com/ionut-t/bark/commit/2dd2577aa2d3bc5fa003db533da33e34b7b64d21))


### Bug Fixes

* **check:** handle empty or partial LLM answers ([#151](https://github.com/ionut-t/bark/issues/151)) ([201833a](https://github.com/ionut-t/bark/commit/201833a02b9a8c903e2ea9994193c845f2dedfcc))
* **findings:** mark findings as unchecked when validation provides no verdict ([#153](https://github.com/ionut-t/bark/issues/153)) ([9ed60ce](https://github.com/ionut-t/bark/commit/9ed60ce23356c99b2007b7b30f39a1393afd44a5))

## [2.33.0](https://github.com/ionut-t/bark/compare/v2.32.0...v2.33.0) (2026-11-20)


### Features

* **llm:** add effort setting to control model thinking ([#150](https://github.com/ionut-t/bark/issues/150)) ([5e759e2](https://github.com/ionut-t/bark/commit/5e759e2d1beb180568618657cffc8cf70f14e111))
* **review:** add support for repository-specific house rules ([#147](https://github.com/ionut-t/bark/issues/147)) ([e0bd195](https://github.com/ionut-t/bark/commit/e0bd19594d649bc208f561f1fbbbd8761a62dabd))

## [2.32.0](https://github.com/ionut-t/bark/compare/v2.31.0...v2.32.0) (2026-11-19)


### Features

* **prreview:** stop recording repeated findings ([#144](https://github.com/ionut-t/bark/issues/144)) ([c0634ef](https://github.com/ionut-t/bark/commit/c0634efd26472d9d4bcd9a61624d78aedd2d3202))
* **review:** add --fail-on to fail a review on severe findings ([ee67ac9](https://github.com/ionut-t/bark/commit/ee67ac96d491c7028c6b018e0a87e3f3299af073))
* **review:** implement incremental pull request reviews ([#140](https://github.com/ionut-t/bark/issues/140)) ([e9fe3a5](https://github.com/ionut-t/bark/commit/e9fe3a53df30677529d589d13b019146b210703e))
* **review:** keep core code first when cutting large diffs ([#146](https://github.com/ionut-t/bark/issues/146)) ([797d531](https://github.com/ionut-t/bark/commit/797d5311ae18e81ab84ed071e6f2d227942bfc98))
* **review:** skip posting reviews with no new findings ([#145](https://github.com/ionut-t/bark/issues/145)) ([c8d672a](https://github.com/ionut-t/bark/commit/c8d672a743fabf7a86e9b6164f868a4187a84028))
* **review:** support dismissing findings via reactions or replies ([#143](https://github.com/ionut-t/bark/issues/143)) ([5b68798](https://github.com/ionut-t/bark/commit/5b687985e1aee09546f5b65726d823c6860c5fc8))


### Bug Fixes

* **review:** keep findings raised before as open in the rewritten verdict ([ee67ac9](https://github.com/ionut-t/bark/commit/ee67ac96d491c7028c6b018e0a87e3f3299af073))

## [2.31.0](https://github.com/ionut-t/bark/compare/v2.30.0...v2.31.0) (2026-11-18)


### Features

* **config:** support XDG base directories and migration ([#133](https://github.com/ionut-t/bark/issues/133)) ([09d6e54](https://github.com/ionut-t/bark/commit/09d6e54ac196492b618f5cb9a359e69946e43a2c))
* **git:** add token-based diff limiting and deprecate line limits ([#131](https://github.com/ionut-t/bark/issues/131)) ([35cabfa](https://github.com/ionut-t/bark/commit/35cabfa1befd271272a104bc9fb11c43e5945f24))


### Bug Fixes

* **actions:** pass inputs via environment variables ([#134](https://github.com/ionut-t/bark/issues/134)) ([601b421](https://github.com/ionut-t/bark/commit/601b421bf3d2bacf464c93808abdcdae8bbd8656))
* **ci:** paginate review comment lookup to prevent duplicates ([#135](https://github.com/ionut-t/bark/issues/135)) ([357b7f9](https://github.com/ionut-t/bark/commit/357b7f959a0b332f86bf4f355bfcdad1f6a65168))
* **git:** enhance pull request context and diff fallback handling ([#138](https://github.com/ionut-t/bark/issues/138)) ([44ae089](https://github.com/ionut-t/bark/commit/44ae089a67aa5c214e5141ccc910ea132a159b47))
* **git:** report truncated diffs in code reviews ([#137](https://github.com/ionut-t/bark/issues/137)) ([a7b563c](https://github.com/ionut-t/bark/commit/a7b563c86c356e0de456bf40b1e7f2f9b0388b45))
* **llm:** detect and signal truncated model output ([#136](https://github.com/ionut-t/bark/issues/136)) ([2771b4d](https://github.com/ionut-t/bark/commit/2771b4d57c257c7ca55f5f19736a898d1b85bcf2))
* **tui:** show loading spinner while preparing data ([#139](https://github.com/ionut-t/bark/issues/139)) ([023e93d](https://github.com/ionut-t/bark/commit/023e93d0abff7c62806e3b985839908b2ce336a6))

## [2.30.0](https://github.com/ionut-t/bark/compare/v2.29.1...v2.30.0) (2026-11-15)


### Features

* **instructions:** allow combining several instructions ([#123](https://github.com/ionut-t/bark/issues/123)) ([ab53b02](https://github.com/ionut-t/bark/commit/ab53b023dbf864d9723e94d720502f2387dbafbd))
* **tui:** add British-themed loading messages and standardise spelling ([#127](https://github.com/ionut-t/bark/issues/127)) ([0b3c3db](https://github.com/ionut-t/bark/commit/0b3c3dbed8a23c9188acef592170377152331d71))
* **tui:** mark findings in-place after automated check ([#126](https://github.com/ionut-t/bark/issues/126)) ([e0b9c6a](https://github.com/ionut-t/bark/commit/e0b9c6af9b129fb0f57391f5093268330d5f2e0f))


### Bug Fixes

* **cmd:** hide unknown metadata from version banner ([#129](https://github.com/ionut-t/bark/issues/129)) ([235ced9](https://github.com/ionut-t/bark/commit/235ced9e2bae55db592d50b6c06693b306d3441a))
* **tui:** ensure commit retry reloads repository state ([#125](https://github.com/ionut-t/bark/issues/125)) ([da93873](https://github.com/ionut-t/bark/commit/da9387366443229d09080ad22ff421fcd0207246))

## [2.29.1](https://github.com/ionut-t/bark/compare/v2.29.0...v2.29.1) (2026-11-12)


### Bug Fixes

* **tui:** prevent blocking terminal background colour queries ([#120](https://github.com/ionut-t/bark/issues/120)) ([a32380f](https://github.com/ionut-t/bark/commit/a32380f728e8c12131a37c3b08a686d38d6e7d4c))

## [2.29.0](https://github.com/ionut-t/bark/compare/v2.28.0...v2.29.0) (2026-11-12)


### Features

* **llm:** infer provider from model name ([#117](https://github.com/ionut-t/bark/issues/117)) ([9a8b87f](https://github.com/ionut-t/bark/commit/9a8b87f8268334131d98f141aec00c4f41db680f))


### Bug Fixes

* **templates:** remove issue references in commit messages ([#119](https://github.com/ionut-t/bark/issues/119)) ([6677a71](https://github.com/ionut-t/bark/commit/6677a710c6a5dd9354d49435e08d10461aa15962))

## [2.28.0](https://github.com/ionut-t/bark/compare/v2.27.1...v2.28.0) (2026-11-12)


### Features

* **commit:** include branch name in prompt context ([#116](https://github.com/ionut-t/bark/issues/116)) ([482ecc7](https://github.com/ionut-t/bark/commit/482ecc7ac84f23f61e4361d1d8d6620375560bd8))
* **config:** add repository-level settings and barkignore ([#113](https://github.com/ionut-t/bark/issues/113)) ([84ea582](https://github.com/ionut-t/bark/commit/84ea5825af67ae3b8b69998b40336cb721ef2e4a))

## [2.27.1](https://github.com/ionut-t/bark/compare/v2.27.0...v2.27.1) (2026-11-10)


### Bug Fixes

* **anthropic:** read all content blocks in Generate ([#111](https://github.com/ionut-t/bark/issues/111)) ([ebf26fb](https://github.com/ionut-t/bark/commit/ebf26fb8c5faed938824992078a9bb9ccc2f73f2))

## [2.27.0](https://github.com/ionut-t/bark/compare/v2.26.0...v2.27.0) (2026-11-09)


### Features

* **check:** set aside findings raised before on pull requests ([#108](https://github.com/ionut-t/bark/issues/108)) ([1d02521](https://github.com/ionut-t/bark/commit/1d02521e2f9f489afdcfd15a5e7d5b9cfec7a3d6))
* **costs:** add model pricing and cost tracking ([#109](https://github.com/ionut-t/bark/issues/109)) ([f0782b9](https://github.com/ionut-t/bark/commit/f0782b9c98e1efcd15f15b06091788302cdfd4f8))
* **review:** add support for posting inline PR comments ([#104](https://github.com/ionut-t/bark/issues/104)) ([11b4b9a](https://github.com/ionut-t/bark/commit/11b4b9adcc75c8b09839a3c482b807a7e8a44945))
* **review:** add support for structured findings ([#102](https://github.com/ionut-t/bark/issues/102)) ([91a1ddd](https://github.com/ionut-t/bark/commit/91a1ddd39da5db11af7960589c7b47d678ca67cb))
* **review:** check structured findings against the changed files ([#105](https://github.com/ionut-t/bark/issues/105)) ([beb0b20](https://github.com/ionut-t/bark/commit/beb0b204b2a72070c2c465d92a42ddc861491369))
* **review:** include related code context in review context ([#107](https://github.com/ionut-t/bark/issues/107)) ([67134d0](https://github.com/ionut-t/bark/commit/67134d0826b1b8905de6d27e6171295f35f39a90))


### Bug Fixes

* **cmd:** restrict --plain flag to relevant subcommands ([#110](https://github.com/ionut-t/bark/issues/110)) ([9144737](https://github.com/ionut-t/bark/commit/914473751ec38aba9f5f04d18ec26f58ad500010))

## [2.26.0](https://github.com/ionut-t/bark/compare/v2.25.1...v2.26.0) (2026-11-08)


### Features

* **config:** improve command flags for consistency ([#94](https://github.com/ionut-t/bark/issues/94)) ([692efde](https://github.com/ionut-t/bark/commit/692efde45920292b5798427b4b718d95b9fa2316))


### Bug Fixes

* **cli:** ensure non-zero exit code on command failure ([#90](https://github.com/ionut-t/bark/issues/90)) ([3dff236](https://github.com/ionut-t/bark/commit/3dff236bd80ce328e1d636654f3e319f5a3f2880))
* **config:** load default values for missing config keys ([#99](https://github.com/ionut-t/bark/issues/99)) ([1a1c50e](https://github.com/ionut-t/bark/commit/1a1c50ee93cf4f399faee2e3bcf94ac51c2514a1))
* **config:** make --config load the given config file ([#97](https://github.com/ionut-t/bark/issues/97)) ([fdc46a1](https://github.com/ionut-t/bark/commit/fdc46a1392913bad08df441abad5cfec337d3ec5))
* **config:** never save one-run overrides to the config file ([#96](https://github.com/ionut-t/bark/issues/96)) ([89323aa](https://github.com/ionut-t/bark/commit/89323aa1d466a457b5c42c5d51794965f65e11d4))
* **config:** prevent data race on config access ([#98](https://github.com/ionut-t/bark/issues/98)) ([326fee0](https://github.com/ionut-t/bark/commit/326fee02f9e73807407d2214b81a5d0a45c64208))
* **git:** handle base branch names containing slashes ([#101](https://github.com/ionut-t/bark/issues/101)) ([3473345](https://github.com/ionut-t/bark/commit/34733453f56c45f35b1855c111e0b9e98c5cdcab))
* **llm:** prevent deadlock when stream and close both error ([#92](https://github.com/ionut-t/bark/issues/92)) ([df8ed33](https://github.com/ionut-t/bark/commit/df8ed33f0f8adf7344d116a824a59f7a44fbb8bc))

## [2.25.1](https://github.com/ionut-t/bark/compare/v2.25.0...v2.25.1) (2026-11-07)


### Bug Fixes

* **config:** ensure empty provider override respects configured value ([#83](https://github.com/ionut-t/bark/issues/83)) ([deed8e2](https://github.com/ionut-t/bark/commit/deed8e2a026a583f629b03f350f3e8c9336306a3))
* **git:** fall back to common branch names for base branch detection ([#88](https://github.com/ionut-t/bark/issues/88)) ([66b0f7e](https://github.com/ionut-t/bark/commit/66b0f7effbc6d713c0a85bf760df421e2666dee0))
* **git:** include untracked files in working tree diff ([#87](https://github.com/ionut-t/bark/issues/87)) ([99f16ae](https://github.com/ionut-t/bark/commit/99f16ae9d78ba30ddfae25554f8180056f4f6a6e))
* **git:** use merge-base for branch diffs ([#86](https://github.com/ionut-t/bark/issues/86)) ([e257b93](https://github.com/ionut-t/bark/commit/e257b930096368799689e7752b8bd99fcd21ea21))
* **git:** use NUL delimiters for robust commit parsing ([#89](https://github.com/ionut-t/bark/issues/89)) ([69d6c73](https://github.com/ionut-t/bark/commit/69d6c73c9f6580ebd75aa664fcd2c104fbbf5bec))

## [2.25.0](https://github.com/ionut-t/bark/compare/v2.24.1...v2.25.0) (2026-11-06)


### Features

* **tui:** enable cursor movement across lines in editor ([#81](https://github.com/ionut-t/bark/issues/81)) ([27fd563](https://github.com/ionut-t/bark/commit/27fd563235d0b928b21f2d8e9c120323e1b64172))

## [2.24.1](https://github.com/ionut-t/bark/compare/v2.24.0...v2.24.1) (2026-10-08)


### Bug Fixes

* **tui:** change regenerate keybinding from ctrl+r to ctrl+g ([#76](https://github.com/ionut-t/bark/issues/76)) ([bcd3610](https://github.com/ionut-t/bark/commit/bcd36108ea828ba664d5110894b67808c874de44))

## [2.24.0](https://github.com/ionut-t/bark/compare/v2.23.0...v2.24.0) (2026-09-02)


### Miscellaneous Chores

* release 2.24.0 ([fc8a987](https://github.com/ionut-t/bark/commit/fc8a987eb95f886f98290061eca2e5c38fd6a090))

## [2.23.0](https://github.com/ionut-t/bark/compare/v2.22.0...v2.23.0) (2026-07-12)


### Features

* **llm:** track and display token usage statistics ([#72](https://github.com/ionut-t/bark/issues/72)) ([31f472c](https://github.com/ionut-t/bark/commit/31f472c2f2353f0181d3b3da9f755ca86632a341))
* **review:** enrich prompts with enclosing code context ([#69](https://github.com/ionut-t/bark/issues/69)) ([69b0c17](https://github.com/ionut-t/bark/commit/69b0c177cd1bf3b2f14b0f774e13714dd8634236))


### Bug Fixes

* **tui:** coalesce stream deltas to prevent UI lag and flicker ([#71](https://github.com/ionut-t/bark/issues/71)) ([f0fcc3f](https://github.com/ionut-t/bark/commit/f0fcc3fb1bd94508b9cfedc5bb1b0cd74410c17a))

## [2.22.0](https://github.com/ionut-t/bark/compare/v2.21.0...v2.22.0) (2026-06-21)


### Features

* **review:** enrich review context ([#64](https://github.com/ionut-t/bark/issues/64)) ([6dc22bc](https://github.com/ionut-t/bark/commit/6dc22bc601ab6e1920695af0ffa531f2a2e1de3d))

## [2.21.0](https://github.com/ionut-t/bark/compare/v2.20.0...v2.21.0) (2026-06-19)


### Features

* **cli:** add flags to override model and provider for the commit cmd ([#63](https://github.com/ionut-t/bark/issues/63)) ([c1098f1](https://github.com/ionut-t/bark/commit/c1098f1e2408c50e73468ab99d593ba51b2fbb6b))
* **llm:** add Anthropic provider support ([#62](https://github.com/ionut-t/bark/issues/62)) ([824167b](https://github.com/ionut-t/bark/commit/824167bddc3393b2f66670a9d8c1bc4838c9e2b4))
* **llm:** add Ollama support ([#60](https://github.com/ionut-t/bark/issues/60)) ([69db58a](https://github.com/ionut-t/bark/commit/69db58aca54d618a8922e4b1947894d38af0322e))
* **tui:** display LLM model in editor status line ([#58](https://github.com/ionut-t/bark/issues/58)) ([8c1b451](https://github.com/ionut-t/bark/commit/8c1b4513f56af5ecef247147718954e4e9d33888))


### Bug Fixes

* **tui:** change help key to f1 to resolve search conflict ([#61](https://github.com/ionut-t/bark/issues/61)) ([a1be5b1](https://github.com/ionut-t/bark/commit/a1be5b1adeab91556f6dd9cb2330ba566e9cf3f4))

## [2.20.0](https://github.com/ionut-t/bark/compare/v2.19.0...v2.20.0) (2026-06-10)


### Features

* **llm:** add OpenAI provider support ([#56](https://github.com/ionut-t/bark/issues/56)) ([c7d7305](https://github.com/ionut-t/bark/commit/c7d730549ca2a1192ca07fe43c4dddc46b10fffd))

## [2.19.0](https://github.com/ionut-t/bark/compare/v2.18.2...v2.19.0) (2026-06-06)


### Features

* **tui:** add support for persisting relative line numbers in editor ([#54](https://github.com/ionut-t/bark/issues/54)) ([7c71100](https://github.com/ionut-t/bark/commit/7c7110011208f057528d57c120567bbe9be7c9fc))

## [2.18.2](https://github.com/ionut-t/bark/compare/v2.18.1...v2.18.2) (2026-06-03)


### Bug Fixes

* **git:** add context support and timeouts to git operations ([#51](https://github.com/ionut-t/bark/issues/51)) ([ea5af6f](https://github.com/ionut-t/bark/commit/ea5af6fd5055eb78748089687a774edf81b20c3b))

## [2.18.1](https://github.com/ionut-t/bark/compare/v2.18.0...v2.18.1) (2026-06-03)


### Bug Fixes

* **tui:** prevent UI blocking by offloading I/O to commands ([#49](https://github.com/ionut-t/bark/issues/49)) ([93c1969](https://github.com/ionut-t/bark/commit/93c1969b80c01945a4d8e9ded62188a40a468fda))

## [2.18.0](https://github.com/ionut-t/bark/compare/v2.17.0...v2.18.0) (2026-05-31)


### Features

* **actions:** add interactive command for GitHub Actions setup ([#47](https://github.com/ionut-t/bark/issues/47)) ([cb32eb6](https://github.com/ionut-t/bark/commit/cb32eb62054d7d1c830cd435a88dbf0bbe59d4ae))
* **config:** local bark instruction overrides ([#48](https://github.com/ionut-t/bark/issues/48)) ([cc99927](https://github.com/ionut-t/bark/commit/cc99927621ca98ccf85d313198ba3c5c41b2f6e1))
* **llm-context:** add option to limit diff lines in prompts ([#45](https://github.com/ionut-t/bark/issues/45)) ([2b5295d](https://github.com/ionut-t/bark/commit/2b5295d6e0367f11150e02e6dae151246289e931))

## [2.17.0](https://github.com/ionut-t/bark/compare/v2.16.0...v2.17.0) (2026-05-30)


### Features

* **pr:** allow custom instructions and model override ([#43](https://github.com/ionut-t/bark/issues/43)) ([c55e7fa](https://github.com/ionut-t/bark/commit/c55e7fa376e43a129a1b6460e87cf2421e0e1086))


### Bug Fixes

* **bark-review:** fail action on empty review output ([ba0840b](https://github.com/ionut-t/bark/commit/ba0840b30b59faad3b292502f36045fbcb647a39))

## [2.16.0](https://github.com/ionut-t/bark/compare/v2.15.1...v2.16.0) (2026-05-28)


### Features

* **review:** enhance configuration and add github action ([#38](https://github.com/ionut-t/bark/issues/38)) ([d78d351](https://github.com/ionut-t/bark/commit/d78d35168d076ce5ddbf70afe2e14df24b412cf0))


### Bug Fixes

* improve CI reliability and CLI I/O behaviour ([a7ba73f](https://github.com/ionut-t/bark/commit/a7ba73f56007ac34e309edf359769e616151bbc5))

## [2.15.1](https://github.com/ionut-t/bark/compare/v2.15.0...v2.15.1) (2026-05-05)


### Bug Fixes

* **tui:** initialise pr description view correctly ([607575c](https://github.com/ionut-t/bark/commit/607575cd7c71973628cec0e60c6249eb630172d5))

## [2.15.0](https://github.com/ionut-t/bark/compare/v2.14.0...v2.15.0) (2026-05-03)


### Features

* **pr:** generate description from an existing GitHub PR ([e006943](https://github.com/ionut-t/bark/commit/e006943c9a213b1e590c95db6adfa7b6c74dafd3))
* **tui:** stream git commit output ([558c5c8](https://github.com/ionut-t/bark/commit/558c5c85275c5f8fe611d667b46138576aed1236))

## [2.14.0](https://github.com/ionut-t/bark/compare/v2.13.0...v2.14.0) (2026-04-16)


### Features

* **review:** add ability to review GitHub pull requests ([c84894c](https://github.com/ionut-t/bark/commit/c84894c410a8539cbcd52014a18b7e40770a05ec))

## [2.13.0](https://github.com/ionut-t/bark/compare/v2.12.2...v2.13.0) (2026-04-12)


### Features

* **module:** adopt go module v2 conventions ([659f2a8](https://github.com/ionut-t/bark/commit/659f2a8230e851f8fc8b2c6688573db506e8295a))

## [2.12.2](https://github.com/ionut-t/bark/compare/v2.12.1...v2.12.2) (2026-03-24)


### Bug Fixes

* **tui:** improve commit view interaction and error handling ([39cda3f](https://github.com/ionut-t/bark/commit/39cda3ff15711d56aa38de5a64a0969b166ba1fe))

## [2.12.1](https://github.com/ionut-t/bark/compare/v2.12.0...v2.12.1) (2026-03-23)


### Bug Fixes

* **tui:** improve commit error display ([0b2707f](https://github.com/ionut-t/bark/commit/0b2707fa71d482c12f081bdad1ae5dcd05f5511f))

## [2.12.0](https://github.com/ionut-t/bark/compare/v2.11.2...v2.12.0) (2026-03-23)


### Features

* update dependencies and fix breaking changes ([e2034eb](https://github.com/ionut-t/bark/commit/e2034eb80a9a36c3af20442a226b015004954891))

## [2.11.2](https://github.com/ionut-t/bark/compare/v2.11.1...v2.11.2) (2026-03-16)


### Bug Fixes

* **context:** refine LLM call timeout handling ([a342b61](https://github.com/ionut-t/bark/commit/a342b6113da9a25aa4b59b5af55e5736a6163769))

## [2.11.1](https://github.com/ionut-t/bark/compare/v2.11.0...v2.11.1) (2026-03-07)


### Bug Fixes

* **git:** use fmt.Fprintf instead of WriteString with Sprintf ([3f24a16](https://github.com/ionut-t/bark/commit/3f24a163c924c89763a104180291f7cad928526c))

## [2.11.0](https://github.com/ionut-t/bark/compare/v2.10.1...v2.11.0) (2026-03-07)


### Features

* **cli:** add plain mode for non-interactive commands ([af18363](https://github.com/ionut-t/bark/commit/af18363437a725f41c294b94a89ea8689fc9b2b1))

## [2.10.1](https://github.com/ionut-t/bark/compare/v2.10.0...v2.10.1) (2026-01-03)


### Bug Fixes

* **tui:** use named constants for list dimensions ([5233881](https://github.com/ionut-t/bark/commit/5233881801943b208e730bf37e076be20a1222bc))

## [2.10.0](https://github.com/ionut-t/bark/compare/v2.9.0...v2.10.0) (2026-01-03)


### Features

* **config:** add option to set maximum diff lines ([cb43d58](https://github.com/ionut-t/bark/commit/cb43d5838ba136003678a5e436328dfdaa6cd143))

## [2.9.0](https://github.com/ionut-t/bark/compare/v2.8.1...v2.9.0) (2026-01-03)


### Features

* **reviewers:** add new reviewer persona ([ab7274f](https://github.com/ionut-t/bark/commit/ab7274fa1a6cefa9999b9258b6bbe1be956b1f88))

## [2.8.1](https://github.com/ionut-t/bark/compare/v2.8.0...v2.8.1) (2025-11-16)


### Bug Fixes

* **utils:** improve code fence normalisation for diff markers ([a82eedd](https://github.com/ionut-t/bark/commit/a82eedd220b41f1d4c5a52816c626990f0c74b60))

## [2.8.0](https://github.com/ionut-t/bark/compare/v2.7.0...v2.8.0) (2025-11-16)


### Features

* **tui:** provide distinct loading messages for commit phases ([ddc0bb4](https://github.com/ionut-t/bark/commit/ddc0bb4bbf33e1ea356505cc37a152e6dd351a33))

## [2.7.0](https://github.com/ionut-t/bark/compare/v2.6.2...v2.7.0) (2025-11-15)


### Features

* **prompts:** add Rust and Zig code review guidelines ([9399ff2](https://github.com/ionut-t/bark/commit/9399ff2b50358b3038d4ba86f91ba382d62b2237))

## [2.6.2](https://github.com/ionut-t/bark/compare/v2.6.1...v2.6.2) (2025-10-26)


### Bug Fixes

* **git:** increase maximum diff line count ([ec0467e](https://github.com/ionut-t/bark/commit/ec0467e658381f0d986c5157bde92d00d0da9060))

## [2.6.1](https://github.com/ionut-t/bark/compare/v2.6.0...v2.6.1) (2025-10-22)


### Bug Fixes

* **tui:** make commit operation non-blocking ([9a7bcbb](https://github.com/ionut-t/bark/commit/9a7bcbb211d2ea1a69443bbd71aa2e7f09a9b000))

## [2.6.0](https://github.com/ionut-t/bark/compare/v2.5.1...v2.6.0) (2025-10-22)


### Features

* **tui:** improve editor search and review experience ([1358b39](https://github.com/ionut-t/bark/commit/1358b39ebea3bd41ae6beb339f13d62f9de0da8f))

## [2.5.1](https://github.com/ionut-t/bark/compare/v2.5.0...v2.5.1) (2025-10-21)


### Bug Fixes

* **tui:** correct prompt and response display ([0cb0a8a](https://github.com/ionut-t/bark/commit/0cb0a8a22a92cd39380519a0742cbfd1d770176c))

## [2.5.0](https://github.com/ionut-t/bark/compare/v2.4.0...v2.5.0) (2025-10-21)


### Features

* **review:** add ability to review staged changes ([85525b8](https://github.com/ionut-t/bark/commit/85525b884222cd8106b10408d370a51eb0715ee6))

## [2.4.0](https://github.com/ionut-t/bark/compare/v2.3.1...v2.4.0) (2025-10-19)


### Features

* **editor:** enable saving and quitting in TUI models ([3902eb4](https://github.com/ionut-t/bark/commit/3902eb4b1c6d242599041c8c99248e5a81edf1bf))

## [2.3.1](https://github.com/ionut-t/bark/compare/v2.3.0...v2.3.1) (2025-10-17)


### Bug Fixes

* **tui:** ensure commit message handling for commit task ([8bcf336](https://github.com/ionut-t/bark/commit/8bcf336bed7dd5d2d2a13914c1c9cbe652333219))

## [2.3.0](https://github.com/ionut-t/bark/compare/v2.2.1...v2.3.0) (2025-10-17)


### Features

* **commit:** add hint option for commit message type ([62b9aac](https://github.com/ionut-t/bark/commit/62b9aac001ac5309addc658958d2b53f95c8df78))
* **review-options:** add interactive branch input for review ([0ddd459](https://github.com/ionut-t/bark/commit/0ddd459edd7fe81074ad2cccbea2ceb274645adf))

## [2.2.1](https://github.com/ionut-t/bark/compare/v2.2.0...v2.2.1) (2025-10-16)


### Bug Fixes

* **review:** properly integrate branch review option ([c8a8d92](https://github.com/ionut-t/bark/commit/c8a8d92ece930b3ca0cf696188caba2c36ba0d83))

## [2.2.0](https://github.com/ionut-t/bark/compare/v2.1.0...v2.2.0) (2025-10-15)


### Features

* **git:** add total files changed to branch info ([4aeae92](https://github.com/ionut-t/bark/commit/4aeae92b01b0b798d1fbf7819267f1e221858c2d))
* **tui:** add retry and prompt view to commit message screen ([892d3fe](https://github.com/ionut-t/bark/commit/892d3fee0483071af86bc17c5c2f6fccc91379cf))

## [2.1.0](https://github.com/ionut-t/bark/compare/v2.0.0...v2.1.0) (2025-10-15)


### Features

* **tui:** enable direct editing of generated PR description ([08aa113](https://github.com/ionut-t/bark/commit/08aa113c0f931d3abb4459c5d1beb4ccd407e9f7))

## [2.0.0](https://github.com/ionut-t/bark/compare/v1.1.0...v2.0.0) (2025-10-15)


### ⚠ BREAKING CHANGES

* **cli:** Review flags previously available directly on the root `bark` command (e.g., `--as`, `--commit`, `--instructions`, `--branch`, `--staged`) have been moved to the new `bark review` subcommand. Users must now explicitly use `bark review` for all code review operations. For example, `bark --as "Linus"` is now `bark review --as "Linus"`.

### Features

* **cli:** introduce commit and PR message generation ([6f718b7](https://github.com/ionut-t/bark/commit/6f718b70c58c2f7255146cc5867a534d77b312c0))

## [1.1.0](https://github.com/ionut-t/bark/compare/v1.0.1...v1.1.0) (2025-10-14)


### Features

* **edit:** allow editing commit message instruction ([6aa9199](https://github.com/ionut-t/bark/commit/6aa9199c67f9fc7952f672174178b6793d988bc5))
* **reviewers:** add Go co-creators reviewer prompts ([dfd7def](https://github.com/ionut-t/bark/commit/dfd7def03efe73726be3cb58d622231981d86a6a))
* **tui:** add option to skip instruction selection ([80edb31](https://github.com/ionut-t/bark/commit/80edb31bf6fc582aa8a21703dbe02432878ce4a8))

## [1.0.1](https://github.com/ionut-t/bark/compare/v1.0.0...v1.0.1) (2025-10-09)


### Bug Fixes

* **version:** improve version string generation ([813a2ff](https://github.com/ionut-t/bark/commit/813a2ffacec989e9eb8fc1db0fb308eb2b568ada))

## 1.0.0 (2025-10-09)


### Features

* **cli:** add commands to delete and edit assets ([006675a](https://github.com/ionut-t/bark/commit/006675af4284bb304afba26b76030489779ae13d))
* **cmd:** add command to create custom instructions ([bd3a6da](https://github.com/ionut-t/bark/commit/bd3a6daf249d943af9045a301c067fb462462517))
* **init:** set up core AI code reviewer application ([d21326a](https://github.com/ionut-t/bark/commit/d21326a96cb438e029fe5527e93afb7091fa2cb9))
* **tui:** standardise list controls ([839f9ca](https://github.com/ionut-t/bark/commit/839f9cae2739c4607eeff592c55e377604347ad6))
* **version:** add detailed version command output ([47b24e0](https://github.com/ionut-t/bark/commit/47b24e083555c27a0d2696ff040c14c6693cc13b))

## 1.0.0 (2025-10-09)


### Features

* **cli:** add commands to delete and edit assets ([006675a](https://github.com/ionut-t/bark/commit/006675af4284bb304afba26b76030489779ae13d))
* **cmd:** add command to create custom instructions ([bd3a6da](https://github.com/ionut-t/bark/commit/bd3a6daf249d943af9045a301c067fb462462517))
* **init:** set up core AI code reviewer application ([d21326a](https://github.com/ionut-t/bark/commit/d21326a96cb438e029fe5527e93afb7091fa2cb9))
* **tui:** standardise list controls ([839f9ca](https://github.com/ionut-t/bark/commit/839f9cae2739c4607eeff592c55e377604347ad6))
* **version:** add detailed version command output ([47b24e0](https://github.com/ionut-t/bark/commit/47b24e083555c27a0d2696ff040c14c6693cc13b))
