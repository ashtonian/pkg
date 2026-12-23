// Package defaults reads what a config type declares as its defaults.
//
//   - [Of] is what a type's default tags and its Defaulters set, as the two
//     trees a load merges beneath every source.
//   - [Elements] fills the defaults of the structs a map or a list holds,
//     which exist only once a source names the element.
//
// It imports cfgerr, schema, input and deepcopy, and no other package of
// config.
package defaults
