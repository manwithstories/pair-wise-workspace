package main

import "encoding/json"

func jsonUnmarshalStd(b []byte, v any) error { return json.Unmarshal(b, v) }
