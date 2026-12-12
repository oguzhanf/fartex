/**
 * A small bus between the global keys, the palette and the screens. A screen
 * registers the commands that it can run. A command that no screen handles does nothing.
 */
import { useEffect, useRef } from "react";

type Handler = () => void;
const handlers = new Map<string, Handler[]>();

export function registerCommand(name: string, fn: Handler): () => void {
  const list = handlers.get(name) ?? [];
  list.push(fn);
  handlers.set(name, list);
  return () => {
    const cur = handlers.get(name) ?? [];
    const i = cur.lastIndexOf(fn);
    if (i >= 0) cur.splice(i, 1);
  };
}

/** Runs the newest handler. Returns false when nothing handles the command. */
export function runCommand(name: string): boolean {
  const list = handlers.get(name);
  const fn = list && list[list.length - 1];
  if (!fn) return false;
  fn();
  return true;
}

export function hasCommand(name: string): boolean {
  return (handlers.get(name)?.length ?? 0) > 0;
}

/** Register a command while the component is mounted, with the latest closure. */
export function useCommand(name: string, fn: Handler): void {
  const ref = useRef(fn);
  ref.current = fn;
  useEffect(() => registerCommand(name, () => ref.current()), [name]);
}

// Dialogs hold the keyboard. While one is open, the global keys stay quiet.
let modals = 0;
export const isModalOpen = (): boolean => modals > 0;

export function useModal(): void {
  useEffect(() => {
    modals += 1;
    return () => {
      modals -= 1;
    };
  }, []);
}
