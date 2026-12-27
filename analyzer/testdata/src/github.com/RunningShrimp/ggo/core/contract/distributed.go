package contract

type AuthPolicy uint8

const (
	PolicyUnset AuthPolicy = iota
	PolicyPublic
	PolicyRequireAuth
	PolicyRequirePerm
)
