# Changelog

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
