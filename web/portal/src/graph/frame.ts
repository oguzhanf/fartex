/**
 * One write for each frame. Input events come faster than frames (a mouse can send several moves
 * between two frames), and each write to the page costs a style update. The coalescer keeps the latest
 * value and writes it once, in the next frame.
 */
export interface Coalescer<T> {
  /** Set the value to write in the next frame. */
  push: (v: T) => void;
  /** Write now what is waiting, if anything, and leave nothing for the frame. */
  flushNow: () => void;
  cancel: () => void;
  waiting: () => boolean;
}

export function createCoalescer<T>(schedule: (cb: () => void) => number, cancelFrame: (id: number) => void, write: (v: T) => void): Coalescer<T> {
  let id = 0;
  let has = false;
  let latest: T;
  const run = () => {
    id = 0;
    if (!has) return;
    has = false;
    write(latest);
  };
  return {
    push(v) {
      latest = v;
      has = true;
      if (!id) id = schedule(run);
    },
    flushNow() {
      if (id) {
        cancelFrame(id);
        id = 0;
      }
      run();
    },
    cancel() {
      if (id) cancelFrame(id);
      id = 0;
      has = false;
    },
    waiting: () => has,
  };
}
