// Package docs embeds the hand-written OpenAPI file into the binary, so GET /docs serves exactly the
// spec in this folder no matter which directory the server is started from. go:embed can only reach
// files in the package's own folder (and below), which is why this tiny package lives next to the file.
//
// Package docs 把手写的 OpenAPI 文件嵌进二进制，所以不管从哪个目录启动服务，GET /docs 返回的都是本目录里的这份文件。
// go:embed 只能读本包所在目录（及子目录）的文件，所以这个小包就放在文件旁边。
package docs

import _ "embed" // enables the //go:embed directive 启用 //go:embed 指令

// OpenAPI is docs/openapi.yaml, read at compile time. OpenAPI 是编译时读入的 docs/openapi.yaml。
//
//go:embed openapi.yaml
var OpenAPI []byte
