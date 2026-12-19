package iterm2

// Regenerate pb/api.pb.go from proto/api.proto (needs protoc and protoc-gen-go on PATH).
//go:generate protoc --proto_path=proto --go_out=pb --go_opt=paths=source_relative --go_opt=Mapi.proto=github.com/mr-vaibh/lazarus/internal/adapters/terminal/iterm2/pb api.proto
