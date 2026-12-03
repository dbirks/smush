# SDK counter fixture

This fixture is generated from `examples/counter` with the packed SDK and `smush build`.
From the repository root, regenerate or check it with:

```sh
bash scripts/regen-sdk-fixture.sh
bash scripts/regen-sdk-fixture.sh --check
```

The script builds `smush`, packs the SDK into a temporary kit, copies the example without
`node_modules`, installs the kit, runs `pnpm install --ignore-workspace` in the copy, and
runs `smush build --project "$tmp/app" --json`. It copies or compares the resulting
`.smush/build/bundle.js` and `manifest.json` byte for byte.
