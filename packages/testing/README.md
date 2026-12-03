# @smush/testing

This package runs mocks only. Mock results are not evidence of behavior on hardware or a simulator.
The deployed app build must reject bundles containing the `__smushTestingMarker` symbol; enforcement belongs in `internal/build`.
