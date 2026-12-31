// Package validate is the validation a load runs when the caller sets none:
// go-playground's rules, read, run and reported by config's terms.
//
//   - [DefaultRules] reads a type's rules once and refuses one no value could
//     be checked by.
//   - [Default] validates a value. [RefuseCycles] first refuses one the
//     validator would walk forever.
//   - [Methods] runs the Validate methods a config's own types have.
//   - [RuleViolation] is a validator's failure as a load reports it, each
//     field named by its key, and [ValidatorKey] the key a validator's
//     namespace stands for.
//
// It imports cfgerr, keypath, schema and input, and no other package of
// config.
package validate
