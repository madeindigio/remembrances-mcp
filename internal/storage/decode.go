package storage

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// The helpers in this file are the one place that turns a decoded query value
// into a Go integer, float or record id string. Values reach the storage layer
// in different kinds depending on the path: the embedded engine returns JSON
// (float64 for every number, strings for record ids), the remote SDK returns
// CBOR kinds (uint64, int64, float32, models.RecordID), and normalizeRemoteRow
// folds most of those into int64, float64 and strings. A type switch written
// for one path silently returned zero on the other; these helpers accept every
// numeric kind and return an error for anything else, so a new kind shows up
// as a failure instead of a wrong number.

// ToInt64 converts a decoded numeric value to an int64. It accepts every Go
// integer and float kind, json.Number and numeric strings. A float must be
// integral and in range, a uint64 must fit in an int64. nil and any other kind
// return an error.
func ToInt64(v interface{}) (int64, error) {
	switch n := v.(type) {
	case nil:
		return 0, fmt.Errorf("decode int: value is missing")
	case int:
		return int64(n), nil
	case int8:
		return int64(n), nil
	case int16:
		return int64(n), nil
	case int32:
		return int64(n), nil
	case int64:
		return n, nil
	case uint:
		if uint64(n) > math.MaxInt64 {
			return 0, fmt.Errorf("decode int: %d overflows int64", n)
		}
		return int64(n), nil
	case uint8:
		return int64(n), nil
	case uint16:
		return int64(n), nil
	case uint32:
		return int64(n), nil
	case uint64:
		if n > math.MaxInt64 {
			return 0, fmt.Errorf("decode int: %d overflows int64", n)
		}
		return int64(n), nil
	case float32:
		return floatToInt64(float64(n))
	case float64:
		return floatToInt64(n)
	case models.Float16:
		return floatToInt64(n.Float64())
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, nil
		}
		f, err := n.Float64()
		if err != nil {
			return 0, fmt.Errorf("decode int: invalid number %q", n.String())
		}
		return floatToInt64(f)
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("decode int: non-numeric string %q", n)
		}
		return i, nil
	default:
		return 0, fmt.Errorf("decode int: unsupported type %T", v)
	}
}

func floatToInt64(f float64) (int64, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, fmt.Errorf("decode int: %v is not an integer", f)
	}
	if f < math.MinInt64 || f >= math.MaxInt64 {
		return 0, fmt.Errorf("decode int: %v overflows int64", f)
	}
	return int64(f), nil
}

// ToInt is ToInt64 narrowed to int.
func ToInt(v interface{}) (int, error) {
	i, err := ToInt64(v)
	if err != nil {
		return 0, err
	}
	if int64(int(i)) != i {
		return 0, fmt.Errorf("decode int: %d overflows int", i)
	}
	return int(i), nil
}

// ToFloat64 converts a decoded numeric value to a float64. It accepts every
// Go integer and float kind, json.Number and a decimal, which the remote SDK
// returns as models.DecimalString and the embedded path as a string. nil and
// any other kind return an error, as does text that is no finite decimal
// number. The errors do not quote the value, which can be user data.
func ToFloat64(v interface{}) (float64, error) {
	switch n := v.(type) {
	case nil:
		return 0, fmt.Errorf("decode float: value is missing")
	case float64:
		return n, nil
	case float32:
		return float64(n), nil
	case models.Float16:
		return n.Float64(), nil
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return 0, fmt.Errorf("decode float: invalid number")
		}
		return f, nil
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		i, err := ToInt64(n)
		if err != nil {
			// Only a uint64 above MaxInt64 gets here.
			if u, ok := n.(uint64); ok {
				return float64(u), nil
			}
			if u, ok := n.(uint); ok {
				return float64(u), nil
			}
			return 0, err
		}
		return float64(i), nil
	case models.DecimalString:
		return ToFloat64(string(n))
	case string:
		// ParseFloat also takes hexadecimal, underscores, NaN and infinity.
		f, err := strconv.ParseFloat(n, 64)
		if err != nil || strings.Trim(n, "0123456789.+-eE") != "" {
			return 0, fmt.Errorf("decode float: non-numeric string")
		}
		return f, nil
	default:
		return 0, fmt.Errorf("decode float: unsupported type %T", v)
	}
}

// RecordIDString returns the "table:key" form of a decoded record id: a
// string as the embedded path and normalizeRemoteRow return it, a
// models.RecordID as the remote SDK decodes it, or the {"Table", "ID"} map a
// JSON round trip of a models.RecordID produces. nil returns "" without an
// error, because an optional record field is legitimately absent. Any other
// kind returns an error; it used to be formatted with %v, which produced
// strings such as "{entities john}" that are not record ids.
func RecordIDString(v interface{}) (string, error) {
	switch id := v.(type) {
	case nil:
		return "", nil
	case string:
		return id, nil
	case models.RecordID:
		return id.String(), nil
	case *models.RecordID:
		if id == nil {
			return "", nil
		}
		return id.String(), nil
	case map[string]interface{}:
		table, ok := id["Table"].(string)
		key, hasKey := id["ID"]
		if !ok || table == "" || !hasKey || key == nil {
			return "", fmt.Errorf("decode record id: map without table and key: %v", id)
		}
		rid := models.NewRecordID(table, key)
		return rid.String(), nil
	default:
		return "", fmt.Errorf("decode record id: unsupported type %T", v)
	}
}
