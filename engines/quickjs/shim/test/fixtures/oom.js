// harness fixture: allocate past the JS heap limit (task case 6)
"use strict";
globalThis.__smushGuest = {
    start: function () {
        var keep = [];
        while (true) {
            keep.push(new Uint8Array(1024 * 1024));
        }
    },
    receive: function () {}
};
