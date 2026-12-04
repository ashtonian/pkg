package backend

// The release of quarry this contract is part of. quarry and its provider
// modules release together at one version, and release-please writes it
// here as it releases them. Each provider module holds its own release
// beside these (its contract.go) and compares them at compile time, so a
// build that pairs a provider with another release of quarry fails there,
// naming both releases.

const ReleaseMajor = 0 // x-release-please-major

const ReleaseMinor = 25 // x-release-please-minor

const ReleasePatch = 0 // x-release-please-patch
