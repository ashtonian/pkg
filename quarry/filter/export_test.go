//go:build unit

package filter

// DecodedPathValue is f's member of root, a document encoding/json
// decoded, read as PathValue read decoded documents: the reading a
// Document's entries are held to.
func DecodedPathValue(root any, f *FieldSchema) (any, bool, error) {
	pathValue, ok, err := decodedPathValue(root, f.Path.Segments, f.DataType, f.Elem)
	return pathValue, ok, err
}
