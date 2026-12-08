# devingress-ui (proof of concept)

A desktop window, built with [GPUI](https://gpui.rs) through
[GPUI Kit](https://github.com/longbridge/gpui-kit), that lists every registered route grouped by
checkout. Search matches every space-separated term against host, upstream, directory, `up --name`,
slug and the tailnet and public URLs. The filters narrow it to tailnet, public or gone routes.

It reads `devingress routes --json`, which needs no lock and no running serve, and changes nothing.

```sh
cargo run --release                         # runs devingress (or $DEVINGRESS) routes --json
cargo run --release -- fixtures/routes.json # reads a JSON file instead
cargo test
```

The fonts, Mona Sans and Monaspace Neon (`assets/fonts`, SIL Open Font License), are built into the
binary.

`rust-toolchain.toml` pins Rust 1.100: the GPUI snapshot uses `str::trim_prefix`, which 1.97 lacks.
On Linux the release binary (about 59 MB) links libxcb and libxkbcommon, and loads libvulkan,
libwayland-client and libEGL at runtime.
