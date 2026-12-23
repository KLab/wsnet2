package common

import (
	"database/sql/driver"
	"encoding/json"

	"golang.org/x/xerrors"
)

// StringList : DBのJSON型カラムに文字列配列として保存する型
type StringList[T ~string] []T

func (l *StringList[T]) Scan(val any) error {
	switch v := val.(type) {
	case nil:
		*l = nil
		return nil
	case []byte:
		*l = nil
		return json.Unmarshal(v, (*[]T)(l))
	case string:
		*l = nil
		return json.Unmarshal([]byte(v), (*[]T)(l))
	}
	return xerrors.Errorf("invalid value type: %T %v", val, val)
}

// Value はJSON文字列を返す.
// []byteで返すとMySQLではバイナリ文字列扱いとなりJSON型に変換できない.
func (l StringList[T]) Value() (driver.Value, error) {
	if l == nil {
		return "[]", nil
	}
	b, err := json.Marshal([]T(l))
	if err != nil {
		return nil, err
	}
	return string(b), nil
}
