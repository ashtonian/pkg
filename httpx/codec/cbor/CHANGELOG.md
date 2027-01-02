# Changelog

## [0.3.2](https://github.com/ashtonian/pkg/compare/httpx/codec/cbor/v0.3.1...httpx/codec/cbor/v0.3.2) (2027-01-02)


### Bug Fixes

* **httpx/codec/cbor:** encode deeply nested long lists in linear time ([#924](https://github.com/ashtonian/pkg/issues/924)) ([9c717c9](https://github.com/ashtonian/pkg/commit/9c717c9d2594e8a7fb0dbd9c084ccd4d6dda2d62))
* **httpx/codec/cbor:** write one value as the same bytes each time ([#920](https://github.com/ashtonian/pkg/issues/920)) ([f1a6221](https://github.com/ashtonian/pkg/commit/f1a62214cc30fa568fa1e0c367270af0256b1ef4)), refs [#916](https://github.com/ashtonian/pkg/issues/916)
* refuse what cannot work when a client or loader is built, and keep two built from one value apart ([#918](https://github.com/ashtonian/pkg/issues/918)) ([6fe9638](https://github.com/ashtonian/pkg/commit/6fe9638e87ab17a4bbc19111a86f3f4eec89d9f9))

## [0.3.1](https://github.com/ashtonian/pkg/compare/httpx/codec/cbor/v0.3.0...httpx/codec/cbor/v0.3.1) (2027-01-01)


### Bug Fixes

* **httpx/codec/cbor:** encode a UUID a value writes in chunks ([#909](https://github.com/ashtonian/pkg/issues/909)) ([6879783](https://github.com/ashtonian/pkg/commit/68797831d5f14dc45aa48b1636c6c32d4278d6a7))


### Performance Improvements

* **httpx/codec/cbor:** read the finished document in less time ([#910](https://github.com/ashtonian/pkg/issues/910)) ([9e01d4d](https://github.com/ashtonian/pkg/commit/9e01d4d3aaee85e7bed857a5e0a0090fe29d1de0)), refs [#905](https://github.com/ashtonian/pkg/issues/905)

## [0.3.0](https://github.com/ashtonian/pkg/compare/httpx/codec/cbor/v0.2.1...httpx/codec/cbor/v0.3.0) (2027-01-01)


### Features

* **httpx/codec/cbor:** exact numbers, and the JSON document of a body ([#898](https://github.com/ashtonian/pkg/issues/898)) ([0695180](https://github.com/ashtonian/pkg/commit/0695180c6186817698622dde7429ea9ffdbdae87))
* **httpx/codec/cbor:** WithGoPeers keeps number types and raw JSON ([#904](https://github.com/ashtonian/pkg/issues/904)) ([0e96295](https://github.com/ashtonian/pkg/commit/0e96295f52201438ad159d6feff9bd86f3fd8901))


### Bug Fixes

* **httpx/codec/cbor:** keep the microseconds of a time in every year ([#896](https://github.com/ashtonian/pkg/issues/896)) ([f77973f](https://github.com/ashtonian/pkg/commit/f77973fedac1b826cab74e851d128a5bb7638476))
* **httpx/codec/cbor:** write a zero UUID as its type's own text ([#903](https://github.com/ashtonian/pkg/issues/903)) ([8d12b7b](https://github.com/ashtonian/pkg/commit/8d12b7bfc2c996eb3dd57aa0b63dc561dd690443))


### Performance Improvements

* **httpx/codec/cbor:** convert short JSON values without a fixed cost ([#901](https://github.com/ashtonian/pkg/issues/901)) ([cc5192f](https://github.com/ashtonian/pkg/commit/cc5192f58e35cc0ec810361cea31023fc71e191f))

## [0.2.1](https://github.com/ashtonian/pkg/compare/httpx/codec/cbor/v0.2.0...httpx/codec/cbor/v0.2.1) (2027-01-01)


### Bug Fixes

* **httpx/codec/cbor:** write a type by its MarshalJSONTo or AppendText ([#894](https://github.com/ashtonian/pkg/issues/894)) ([d1e0f8a](https://github.com/ashtonian/pkg/commit/d1e0f8a313f800b9e108f07e2f99e47bcf405377))

## [0.2.0](https://github.com/ashtonian/pkg/compare/httpx/codec/cbor/v0.1.0...httpx/codec/cbor/v0.2.0) (2026-12-31)


### ⚠ BREAKING CHANGES

* **httpx/codec/cbor:** v0.1.0 cannot read an integer field with the json string option as this version writes it. Update readers before writers.

### Bug Fixes

* **httpx/codec/cbor:** follow encoding/json's omitempty, and write quoted integers as numbers ([#889](https://github.com/ashtonian/pkg/issues/889)) ([e3c7033](https://github.com/ashtonian/pkg/commit/e3c70339a00df499f2130d04f98557970e872a4b)), refs [#885](https://github.com/ashtonian/pkg/issues/885) [#886](https://github.com/ashtonian/pkg/issues/886)

## 0.1.0 (2026-12-31)


### Features

* **httpx/codec/cbor:** add a CBOR codec that keeps encoding/json's fields ([#879](https://github.com/ashtonian/pkg/issues/879)) ([e47e36d](https://github.com/ashtonian/pkg/commit/e47e36da41e4c1b07de2bbeb55a0dc4316d999ef)), refs [#864](https://github.com/ashtonian/pkg/issues/864)
