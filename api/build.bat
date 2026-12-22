@echo off
rmdir /s /q release
go env -w GO111MODULE=on
go env -w GOPROXY=https://goproxy.cn,direct
go env -w CGO_ENABLED=1
go env -w GOOS=windows
go env -w GOARCH=amd64
go run ./cmd/openapigen || exit /b 1
pushd swagger-ui || exit /b 1
call bun install --frozen-lockfile --ignore-scripts || (popd & exit /b 1)
call bun run build || (popd & exit /b 1)
popd
go build -tags timberjack_nozstd -o release/apimain.exe cmd/apimain.go
xcopy resources release\resources /E /I /Y
xcopy docs release\docs /E /I /Y
xcopy conf release\conf /E /I /Y
mkdir release\runtime
mkdir release\data