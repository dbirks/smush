import type { LogLevel, PreviewProfile } from "./protocol/types.js";
import { SmushVm } from "./vm.js";

type FrameToWorkerMsg =
  | { t: "load"; bundle: string; profile: PreviewProfile; wasmUrl?: string }
  | { t: "deliver"; json: string }
  | { t: "dispose" };

type WorkerToFrameMsg =
  | { t: "post"; json: string }
  | { t: "log"; level: LogLevel; message: string }
  | { t: "fatal"; message: string }
  | { t: "loaded"; ok: boolean };

let vm: SmushVm | null = null;

function emit(msg: WorkerToFrameMsg): void {
  self.postMessage(msg);
}

self.addEventListener("message", (event: MessageEvent<FrameToWorkerMsg>) => {
  const msg = event.data;
  if (!msg || typeof msg !== "object") return;

  switch (msg.t) {
    case "load": {
      if (vm) {
        vm.dispose();
        vm = null;
      }
      void (async () => {
        try {
          const created = await SmushVm.create(
            msg.profile,
            {
              onPost: (json) => emit({ t: "post", json }),
              onLog: (level, message) => emit({ t: "log", level, message }),
              onFatal: (message) => emit({ t: "fatal", message }),
            },
            { wasmUrl: msg.wasmUrl },
          );
          vm = created;
          const evalOk = created.evalBundle(msg.bundle, "bundle.js");
          if (!evalOk) {
            emit({ t: "loaded", ok: false });
            return;
          }
          const startOk = created.start();
          emit({ t: "loaded", ok: startOk });
        } catch (err) {
          emit({
            t: "fatal",
            message: err instanceof Error ? err.message : String(err),
          });
          emit({ t: "loaded", ok: false });
        }
      })();
      return;
    }
    case "deliver": {
      if (vm && !vm.isDisposed) {
        vm.deliver(msg.json);
      }
      return;
    }
    case "dispose": {
      if (vm) {
        vm.dispose();
        vm = null;
      }
      return;
    }
  }
});
