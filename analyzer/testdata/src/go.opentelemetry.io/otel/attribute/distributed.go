package attribute

type Key string
type Set struct{}

func (Key) String(string) KeyValue         { return KeyValue{} }
func (Key) Int(int) KeyValue               { return KeyValue{} }
func NewSet(...KeyValue) Set               { return Set{} }
func Int(k string, v int) KeyValue         { return KeyValue{} }
func Float64(k string, v float64) KeyValue { return KeyValue{} }
func Int64(k string, v int64) KeyValue     { return KeyValue{} }
