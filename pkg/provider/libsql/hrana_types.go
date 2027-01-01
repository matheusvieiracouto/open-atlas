// Package libsql implements the pure-Go, zero-CGO libSQL provider over the
// Hrana v2 protocol (HTTP /v2/pipeline and RFC 6455 WebSocket) for Stratum (Gate G9).
package libsql

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// Hrana v2 Value types as defined by the libSQL Hrana protocol specification.
// Note: integer values are encoded as decimal JSON strings to preserve full
// 64-bit signed precision (> 2^53).
type Value struct {
	Type   string `json:"type"`             // "null" | "integer" | "float" | "text" | "blob"
	Value  any    `json:"value,omitempty"`  // string (for integer/text) or float64 (for float)
	Base64 string `json:"base64,omitempty"` // standard base64 (for blob)
}

// ToHranaValue converts a Go argument into a Hrana v2 wire Value.
func ToHranaValue(v any) (Value, error) {
	if v == nil {
		return Value{Type: "null"}, nil
	}
	switch x := v.(type) {
	case Value:
		return x, nil
	case int:
		return Value{Type: "integer", Value: strconv.FormatInt(int64(x), 10)}, nil
	case int8:
		return Value{Type: "integer", Value: strconv.FormatInt(int64(x), 10)}, nil
	case int16:
		return Value{Type: "integer", Value: strconv.FormatInt(int64(x), 10)}, nil
	case int32:
		return Value{Type: "integer", Value: strconv.FormatInt(int64(x), 10)}, nil
	case int64:
		return Value{Type: "integer", Value: strconv.FormatInt(x, 10)}, nil
	case uint:
		if uint64(x) > math.MaxInt64 {
			return Value{}, fmt.Errorf("libsql: uint %d overflows signed int64", x)
		}
		return Value{Type: "integer", Value: strconv.FormatInt(int64(x), 10)}, nil
	case uint64:
		if x > math.MaxInt64 {
			return Value{}, fmt.Errorf("libsql: uint64 %d overflows signed int64", x)
		}
		return Value{Type: "integer", Value: strconv.FormatInt(int64(x), 10)}, nil
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return Value{}, fmt.Errorf("libsql: non-finite float32 %v cannot be encoded in Hrana JSON", x)
		}
		return Value{Type: "float", Value: f}, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return Value{}, fmt.Errorf("libsql: non-finite float64 %v cannot be encoded in Hrana JSON", x)
		}
		return Value{Type: "float", Value: x}, nil
	case bool:
		if x {
			return Value{Type: "integer", Value: "1"}, nil
		}
		return Value{Type: "integer", Value: "0"}, nil
	case string:
		return Value{Type: "text", Value: x}, nil
	case []byte:
		return Value{Type: "blob", Base64: base64.StdEncoding.EncodeToString(x)}, nil
	default:
		return Value{Type: "text", Value: fmt.Sprint(x)}, nil
	}
}

// GoValue decodes a Hrana v2 Value into a native Go value (nil, int64, float64, string, []byte).
func (v Value) GoValue() (any, error) {
	switch v.Type {
	case "", "null":
		return nil, nil
	case "integer":
		if v.Value == nil {
			return nil, fmt.Errorf("libsql: integer Hrana value has nil payload")
		}
		switch raw := v.Value.(type) {
		case string:
			return strconv.ParseInt(raw, 10, 64)
		case json.Number:
			return raw.Int64()
		case float64:
			if math.IsNaN(raw) || math.IsInf(raw, 0) || raw != math.Trunc(raw) || raw < math.MinInt64 || raw > float64(math.MaxInt64) {
				return nil, fmt.Errorf("libsql: invalid float64 %v for integer Hrana value", raw)
			}
			return int64(raw), nil
		default:
			return strconv.ParseInt(fmt.Sprint(raw), 10, 64)
		}
	case "float":
		if v.Value == nil {
			return nil, fmt.Errorf("libsql: float Hrana value has nil payload")
		}
		switch raw := v.Value.(type) {
		case float64:
			return raw, nil
		case json.Number:
			return raw.Float64()
		case string:
			return strconv.ParseFloat(raw, 64)
		default:
			return strconv.ParseFloat(fmt.Sprint(raw), 64)
		}
	case "text":
		if v.Value == nil {
			return "", nil
		}
		if s, ok := v.Value.(string); ok {
			return s, nil
		}
		return fmt.Sprint(v.Value), nil
	case "blob":
		return base64.StdEncoding.DecodeString(v.Base64)
	default:
		return nil, fmt.Errorf("libsql: unknown Hrana value type %q", v.Type)
	}
}

type Col struct {
	Name     *string `json:"name,omitempty"`
	DeclType *string `json:"decltype,omitempty"`
}

type NamedArg struct {
	Name  string `json:"name"`
	Value Value  `json:"value"`
}

type Stmt struct {
	SQL       string     `json:"sql"`
	Args      []Value    `json:"args,omitempty"`
	NamedArgs []NamedArg `json:"named_args,omitempty"`
	WantRows  *bool      `json:"want_rows,omitempty"`
}

type StmtResult struct {
	Cols             []Col     `json:"cols"`
	Rows             [][]Value `json:"rows"`
	AffectedRowCount uint64    `json:"affected_row_count"`
	LastInsertRowID  *string   `json:"last_insert_rowid,omitempty"` // decimal string in Hrana v2
	ReplicationIndex *string   `json:"replication_index,omitempty"`
}

type HranaError struct {
	Message string `json:"message"`
	Code    string `json:"code,omitempty"`
}

func (e *HranaError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return fmt.Sprintf("libsql hrana (%s): %s", e.Code, e.Message)
	}
	return fmt.Sprintf("libsql hrana: %s", e.Message)
}

type BatchCond struct {
	Type  string      `json:"type"` // "ok" | "error" | "not" | "and" | "or"
	Step  *uint32     `json:"step,omitempty"`
	Cond  *BatchCond  `json:"cond,omitempty"`
	Conds []BatchCond `json:"conds,omitempty"`
}

type BatchStep struct {
	Condition *BatchCond `json:"condition,omitempty"`
	Stmt      Stmt       `json:"stmt"`
}

type Batch struct {
	Steps []BatchStep `json:"steps"`
}

type BatchResult struct {
	StepResults []*StmtResult `json:"step_results"`
	StepErrors  []*HranaError `json:"step_errors"`
}

type StreamRequest struct {
	Type  string `json:"type"` // "execute" | "batch" | "close"
	Stmt  *Stmt  `json:"stmt,omitempty"`
	Batch *Batch `json:"batch,omitempty"`
}

type StreamResponse struct {
	Type   string       `json:"type"` // "execute" | "batch" | "close"
	Result *StmtResult  `json:"result,omitempty"`
	Batch  *BatchResult `json:"batch_result,omitempty"`
}

type StreamResult struct {
	Type     string          `json:"type"` // "ok" | "error"
	Response *StreamResponse `json:"response,omitempty"`
	Error    *HranaError     `json:"error,omitempty"`
}

type PipelineReq struct {
	Baton    *string         `json:"baton,omitempty"`
	Requests []StreamRequest `json:"requests"`
}

type PipelineResp struct {
	Baton   *string        `json:"baton,omitempty"`
	BaseURL *string        `json:"base_url,omitempty"`
	Results []StreamResult `json:"results"`
}

// WebSocket Hrana JSON message envelopes.
type wsClientMsg struct {
	Type      string     `json:"type"` // "hello" | "request"
	JWT       *string    `json:"jwt,omitempty"`
	RequestID int32      `json:"request_id,omitempty"`
	Request   *wsRequest `json:"request,omitempty"`
}

type wsRequest struct {
	Type     string `json:"type"` // "open_stream" | "close_stream" | "execute" | "batch"
	StreamID int32  `json:"stream_id"`
	Stmt     *Stmt  `json:"stmt,omitempty"`
	Batch    *Batch `json:"batch,omitempty"`
}

type wsServerMsg struct {
	Type      string      `json:"type"` // "hello_ok" | "hello_error" | "response_ok" | "response_error"
	RequestID int32       `json:"request_id,omitempty"`
	Error     *HranaError `json:"error,omitempty"`
	Response  *wsResponse `json:"response,omitempty"`
}

type wsResponse struct {
	Type        string       `json:"type"` // "open_stream" | "close_stream" | "execute" | "batch"
	Result      *StmtResult  `json:"result,omitempty"`
	BatchResult *BatchResult `json:"batch_result,omitempty"`
}

func boolPtr(b bool) *bool { return &b }

// UnmarshalJSON decodes both real Hrana v2 HTTP ("type":"batch" with "result": BatchResult)
// and legacy/mock ("batch_result": BatchResult) wire shapes.
func (r *StreamResponse) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type        string          `json:"type"`
		Result      json.RawMessage `json:"result,omitempty"`
		BatchResult *BatchResult    `json:"batch_result,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	r.Type = raw.Type
	r.Result = nil
	r.Batch = raw.BatchResult
	if len(raw.Result) > 0 && string(raw.Result) != "null" {
		if raw.Type == "batch" {
			var br BatchResult
			if err := json.Unmarshal(raw.Result, &br); err != nil {
				return err
			}
			r.Batch = &br
		} else {
			var sr StmtResult
			if err := json.Unmarshal(raw.Result, &sr); err != nil {
				return err
			}
			r.Result = &sr
		}
	}
	return nil
}

// UnmarshalJSON decodes both "result" and "batch_result" for WebSocket Hrana batch responses.
func (r *wsResponse) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type        string          `json:"type"`
		Result      json.RawMessage `json:"result,omitempty"`
		BatchResult *BatchResult    `json:"batch_result,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	r.Type = raw.Type
	r.Result = nil
	r.BatchResult = raw.BatchResult
	if len(raw.Result) > 0 && string(raw.Result) != "null" {
		if raw.Type == "batch" {
			var br BatchResult
			if err := json.Unmarshal(raw.Result, &br); err != nil {
				return err
			}
			r.BatchResult = &br
		} else {
			var sr StmtResult
			if err := json.Unmarshal(raw.Result, &sr); err != nil {
				return err
			}
			r.Result = &sr
		}
	}
	return nil
}
