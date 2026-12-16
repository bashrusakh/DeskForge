package cache

import (
	"encoding/json"
)

type Handler interface {
	Get(key string, value interface{}) error
	Set(key string, value interface{}, exp int) error
	Gc() error
}

// MaxTimeOut 

const (
	TypeMem    = "memory"
	TypeRedis  = "redis"
	TypeFile   = "file"
	MaxTimeOut = 365 * 24 * 3600
)

func New(typ string) Handler {
	var cache Handler
	switch typ {
	case TypeFile:
		cache = NewFileCache()
	case TypeRedis:
		cache = new(RedisCache)
	case TypeMem: // memory
		cache = NewMemoryCache(0)
	default:
		cache = NewMemoryCache(0)
	}
	return cache
}

func EncodeValue(value interface{}) (string, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func DecodeValue(value string, rtv interface{}) error {
	err := json.Unmarshal(([]byte)(value), rtv)
	return err
}
