.PHONY: build windows installer test e2e res fmt

build:            ## development build for this OS
	go build -o adm ./cmd/adm

windows:          ## ADM.exe (cross-compiles from any OS)
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-H=windowsgui -buildid=" -o ADM.exe ./cmd/adm

installer:        ## dist/ADM-Setup-<version>.exe (needs NSIS: apt install nsis, or makensis on Windows)
	mkdir -p dist
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-H=windowsgui -buildid=" -o dist/ADM.exe ./cmd/adm
	makensis -V2 -DVERSION=$$(sed -n 's/.*AppVersion *= *"\(.*\)"/\1/p' cmd/adm/config.go) installer/adm.nsi

test:
	gofmt -l . | (! grep .)
	go vet ./...
	GOOS=windows GOARCH=amd64 go vet ./...
	go test -race ./...

e2e: build
	python tests/e2e/test_e2e.py ./adm

res:              ## rebuild icon/version/manifest resources (needs llvm-windres)
	cd cmd/adm/winres && llvm-windres --target=x86_64-w64-mingw32 -O coff adm.rc -o ../rsrc_windows_amd64.syso
	# or: x86_64-w64-mingw32-windres --preprocessor=cpp --preprocessor-arg=-xc --preprocessor-arg=-P -O coff adm.rc -o ../rsrc_windows_amd64.syso
