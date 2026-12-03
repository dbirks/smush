(function () {
  var count = 0;
  function render() {
    __smushHost.post(JSON.stringify({
      type: "ui.commit",
      tree: {
      protocol: 1,
      instanceId: "raw-counter-1",
      revision: count,
      root: {
        id: "scr",
        type: "Screen",
        props: { title: "Counter" },
        children: [
          {
            id: "stack",
            type: "VStack",
            props: { spacing: 10, alignment: "center" },
            children: [
              { id: "count-txt", type: "Text", props: { text: String(count), testId: "count-value", style: { fontSize: "largeTitle", fontWeight: "bold" } }, children: [] },
              { id: "inc-btn", type: "Button", props: { label: "Increment", role: "primary", onPress: "h1", testId: "increment" }, children: [] }
            ]
          }
        ]
      }
      }
    }));
  }
  globalThis.__smushGuest = {
    start: function () {
      __smushHost.post(JSON.stringify({ type: "ready", entryKind: "script" }));
      render();
    },
    receive: function (raw) {
      var msg = JSON.parse(raw);
      if (msg.type === "ui.event" && msg.handlerId === "h1") {
        count += 1;
        render();
      }
    }
  };
})();

// b1
