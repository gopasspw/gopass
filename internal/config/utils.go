package config

import (
	"context"
	"strconv"
)

// AsBool converts a string to a bool value.
func AsBool(s string) bool {
	return AsBoolWithDefault(s, false)
}

// AsBoolWithDefault converts a string to a bool value with a default value.
func AsBoolWithDefault(s string, def bool) bool {
	if s == "" {
		return def
	}

	switch s {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

// AsInt converts a string to an integer value.
func AsInt(s string) int {
	return AsIntWithDefault(s, 0)
}

// AsIntWithDefault converts a string to an integer value with a default value.
func AsIntWithDefault(s string, def int) int {
	if s == "" {
		return def
	}

	i, err := strconv.Atoi(s)
	if err != nil {
		return def
	}

	return i
}

// Bool returns a bool value from the config in the context.
func Bool(ctx context.Context, key string) bool {
	cfg, mp := FromContext(ctx)

	return AsBool(cfg.GetM(mp, key))
}

// String returns a string value from the config in the context.
func String(ctx context.Context, key string) string {
	cfg, mp := FromContext(ctx)

	return cfg.GetM(mp, key)
}

// UserBool returns a bool value from the config in the context, ignoring the
// per-store configs. See [Config.GetUser].
func UserBool(ctx context.Context, key string) bool {
	cfg, _ := FromContext(ctx)

	return AsBool(cfg.GetUser(key))
}

// UserString returns a string value from the config in the context, ignoring
// the per-store configs. See [Config.GetUser].
func UserString(ctx context.Context, key string) string {
	cfg, _ := FromContext(ctx)

	return cfg.GetUser(key)
}

// UserMountString returns a string value from user-controlled config scopes
// (env, per-mount user override store.<mount>.<key>, global, system, preset),
// ignoring repository-tracked per-store configs. See [Config.LookupUserM].
func UserMountString(ctx context.Context, key string) string {
	cfg, mp := FromContext(ctx)
	v, _ := cfg.LookupUserM(mp, key)

	return v
}

// UserStrings returns all values for the given list config key from the
// context, ignoring the per-store configs. See [Config.GetUser].
func UserStrings(ctx context.Context, key string) []string {
	cfg, _ := FromContext(ctx)

	return cfg.GetAllUser(key)
}

// UserOrStoreBool returns true if the key is true in the user-level config or
// in the config of the store. Use it for options that restrict gopass: a
// store can turn them on, but not off.
func UserOrStoreBool(ctx context.Context, key string) bool {
	return UserBool(ctx, key) || Bool(ctx, key)
}

// UserOrStoreInt returns the value of key in the config of the store if it is
// at least the user-level value or, when the user-level config has none, at
// least floor. Otherwise it returns the user-level value. Use it for options
// like a default length: a store can raise them, but not lower them.
func UserOrStoreInt(ctx context.Context, key string, floor int) int {
	cfg, _ := FromContext(ctx)

	user := AsInt(cfg.GetUser(key))
	if user > 0 {
		floor = user
	}

	if v := Int(ctx, key); v >= floor {
		return v
	}

	return user
}

// Int returns an integer value from the config in the context.
func Int(ctx context.Context, key string) int {
	cfg, mp := FromContext(ctx)

	return AsInt(cfg.GetM(mp, key))
}

// UserInt returns an integer value from the config in the context, ignoring
// the per-store configs. See [Config.GetUser].
func UserInt(ctx context.Context, key string) int {
	cfg, _ := FromContext(ctx)

	return AsInt(cfg.GetUser(key))
}

// Strings returns all values for the given list config key from the context.
func Strings(ctx context.Context, key string) []string {
	cfg, mp := FromContext(ctx)

	return cfg.GetAllM(mp, key)
}
