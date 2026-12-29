package attribute

type Value struct{}

type KeyValue struct {
	Key   Key
	Value Value
}

func String(k, v string) KeyValue { return KeyValue{} }
func StringValue(v string) Value  { return Value{} }
