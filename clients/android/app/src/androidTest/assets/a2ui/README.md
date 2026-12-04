# a2ui androidTest asset

`bundle.js` is the **built** A2UI starter app for AC-24: the `smush build --target android`
output of `examples/a2ui` (app id `dev.smush.example.a2ui`, `capabilities = []`). It is committed so
`A2uiStarterTest` can boot the same bytes a device boots in the app's QuickJS host.

Do not edit it. Regenerate (and diff) with:

```sh
scripts/regen-a2ui-android-fixture.sh          # write
scripts/regen-a2ui-android-fixture.sh --check  # fail if this file differs from a fresh build
```

The project is staged through an SDK kit during the build, so the bundle is byte-reproducible from
`examples/a2ui` + the `@smush/*` sources (no absolute paths, no timestamps in the output).
Mock-host evidence for the same starter lives in `examples/a2ui/tests/`.
