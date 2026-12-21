//go:build tools

// Package deps pins the project's third-party modules so `go mod tidy` keeps them
// in go.mod/go.sum before any package imports them. It is never compiled.
// Package deps 用于在业务代码引用之前固定第三方依赖，让 go mod tidy 保留它们；它不会被编译。
package deps

import (
	_ "github.com/cloudwego/hertz/pkg/app/server"
	_ "github.com/cloudwego/hertz/pkg/common/ut"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/stretchr/testify/require"
)
