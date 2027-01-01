package postgres

import "encoding/json"

func unmarshalJSONStrings(raw string, dst *[]string) error {
	return json.Unmarshal([]byte(raw), dst)
}

func marshalJSONStrings(vals []string) (string, error) {
	if len(vals) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(vals)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
