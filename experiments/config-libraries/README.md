# Configuration library probes

These tests compare configuration libraries in isolation. They are not operator
implementations. Some tests assert unwanted behavior to make a limitation
reproducible, so a passing test does not mean the library meets the operator's
requirements.

| Files | Libraries |
| --- | --- |
| `aconfig_test.go` | aconfig |
| `ardan_conf_test.go` | ardanlabs/conf |
| `boa_test.go` | BOA |
| `config_test.go`, `go_flags_json_test.go` | go-flags |
| `ff_direct_test.go`, `ff_json_test.go` | ff v4 |
| `flagsfiller_behavior_test.go`, `flagsfiller_race_test.go` | go-flagsfiller + flagx |
| `kong_test.go`, `kong_bridge_test.go` | Kong |
| `opts_test.go` | opts |
| `sflags_flagx_test.go` | sflags + flagx |
| `urfave_cli_test.go` | urfave/cli + sflags |

Run the ordinary probes with:

```sh
go test -v ./...
```

The following opt-in test is expected to report a data race in
go-flagsfiller's concurrent custom-type registration:

```sh
RUN_FLAGSFILLER_RACE=1 go test -race -count=1 -run TestFlagsfillerConcurrentTextRegistration
```
