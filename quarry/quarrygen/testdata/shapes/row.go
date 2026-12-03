package shapes

import (
	"encoding/json"
	"time"
)

type Spec struct {
	Count int `json:"count"`
}

type Part struct {
	Contains string `json:"contains" bson:"contains" quarry:"filter" filter_ops:"eq"`
}

type Box[T any] struct{ Value T }

// Row declares a document under a request name another member has in JSON.
type Row struct {
	Parts     []Part                    `json:"parts" bson:"parts" db:"parts" quarry:"filter" filter_ops:"contains"`
	ID        string                    `json:"id" bson:"id" db:"id" quarry:"filter"`
	Document  Spec                      `json:"document" bson:"spec" db:"document" quarry:"filter,patch" filter_ops:"eq"`
	Label     string                    `json:"spec" bson:"label" db:"label" quarry:"filter"`
	Tags      []string                  `json:"tags" bson:"tags" db:"tags" quarry:"filter"`
	TagsValue string                    `json:"tags_value" bson:"tags_value" db:"tags_value" quarry:"filter"`
	Stamped   Box[time.Time]            `json:"stamped" bson:"stamped" db:"stamped" quarry:"filter,patch" filter_ops:"eq"`
	Archive   Box[Box[json.RawMessage]] `json:"archive" bson:"archive" db:"archive" quarry:"patch"`
	Inline    struct {
		Detail *Spec `json:"detail,omitempty"`
	} `json:"inline" bson:"inline" db:"inline" quarry:"filter,patch" filter_ops:"eq"`
}
