package preparation

import (
	"hiops/internal/delivery/wire"
)

func Text(v any) any {
	if v == nil {
		return nil
	}
	return wire.Str(v)
}
