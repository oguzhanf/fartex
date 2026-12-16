// Package containment embeds the reviewed candidate policy. It grants no live authority.
package containment

import _ "embed"

//go:embed policy.json
var policy string

func Policy() []byte { return []byte(policy) }
