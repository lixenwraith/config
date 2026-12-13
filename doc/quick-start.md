# Quick start

Use Go 1.27.1 and TOML tags. Register defaults before loading sources:

```go
cfg := config.New()
if err := cfg.Register("server.port", uint16(8080)); err != nil {
	return err
}
if err := cfg.LoadFile("config.toml"); err != nil && !errors.Is(err, config.ErrConfigNotFound) {
	return err
}
if err := cfg.LoadEnv("APP_"); err != nil {
	return err
}
if err := cfg.LoadCLI(os.Args[1:]); err != nil {
	return err
}
port, err := config.GetTyped[uint16](cfg, "server.port")
```

`APP_SERVER_PORT=9000` and `--server.port=9001` address the same registered path;
the command line outranks the environment, which outranks the file. `LoadEnv`
without a prefix reads only the variables a path names for itself. In the file a
path is a key in its table:

```toml
[server]
port = 8080
```

For a typed application, use `NewBuilder().WithTarget(&settings)` as shown in the
[README](../README.md). Build fills the target once; `AsStruct` gives later states
as new copies, and keeping an old one is safe.

- A missing file is `ErrConfigNotFound`. Build returns it with a usable Config when
  nothing else failed, so test the Config for nil, or the other kinds first. Every
  other failure returns no Config.
- `MustBuild` and `MustQuick` panic whenever there is no Config, so on anything but
  a missing file.
- `Quick(defaults, envPrefix, file)`, `QuickCustom` and `QuickTyped` are builder
  chains over the file, the environment and `os.Args`.
- The running program changes a value with `Set`, and keeps it across restarts
  with [Persist](document.md).
