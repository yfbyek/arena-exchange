// Package docs embeds the hand-written OpenAPI file and the interactive docs page into the binary, so
// GET /openapi.yaml, /v1/docs and /docs serve exactly the files in this folder no matter which directory
// the server is started from. go:embed can only reach files in the package's own folder (and below),
// which is why this tiny package lives next to the files.
//
// Package docs 把手写的 OpenAPI 文件和交互式文档页嵌进二进制，所以不管从哪个目录启动服务，
// GET /openapi.yaml、/v1/docs 和 /docs 返回的都是本目录里的这些文件。go:embed 只能读本包所在目录（及子目录）的文件，
// 所以这个小包就放在文件旁边。
package docs

import _ "embed" // enables the //go:embed directive 启用 //go:embed 指令

// OpenAPI is docs/openapi.yaml, read at compile time: the single source of truth for the API contract
// (the Go contract test checks the handlers against it; web/lib/api-types.ts is generated from it).
// OpenAPI 是编译时读入的 docs/openapi.yaml：接口约定的唯一来源（Go 契约测试拿它核对处理函数；web/lib/api-types.ts 由它生成）。
//
//go:embed openapi.yaml
var OpenAPI []byte

// Page is docs/openapi.html: an HTML page that renders /openapi.yaml with Scalar (served at GET /docs).
// Page 是 docs/openapi.html：用 Scalar 渲染 /openapi.yaml 的 HTML 页面（在 GET /docs 返回）。
//
//go:embed openapi.html
var Page []byte
