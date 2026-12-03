// harness fixture: counter guest; one ui.event -> revision 2 with text "1" (task case 2)
"use strict";
(function () {
    var count = 0;
    function commit() {
        globalThis.__smushHost.post(JSON.stringify({
            type: "ui.commit",
            tree: {
                protocol: 1,
                instanceId: "i1",
                revision: count + 1,
                root: { id: "n0", type: "Text", props: { text: String(count) }, children: [] }
            }
        }));
    }
    globalThis.__smushGuest = {
        start: commit,
        receive: function (m) {
            var msg = JSON.parse(m);
            if (msg.type === "ui.event") {
                count += 1;
                commit();
            }
        }
    };
})();
