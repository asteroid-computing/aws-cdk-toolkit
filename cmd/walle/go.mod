module github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle

go 1.27.0

require (
	github.com/alecthomas/kong v1.16.1
	golang.org/x/mod v0.43.0
)

require (
	github.com/BurntSushi/toml v1.4.1-0.20240526193622-a339e1f7089c // indirect
	github.com/google/licensecheck v0.3.1 // indirect
	github.com/google/safehtml v0.0.3-0.20211026203422-d6f0e11a5516 // indirect
	golang.org/x/exp v0.0.0-20261201173642-769317750722 // indirect
	golang.org/x/exp/typeparams v0.0.0-20261113113407-e3970619a1a4 // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/pkgsite v0.7.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/tools v0.53.1-0.20261126161324-9b1bd87ef490 // indirect
	honnef.co/go/tools v0.8.2 // indirect
	rsc.io/markdown v0.0.0-20231214224604-88bb533a6020 // indirect
)

tool (
	golang.org/x/exp/cmd/gorelease
	golang.org/x/pkgsite/cmd/pkgsite
	honnef.co/go/tools/cmd/staticcheck
)
