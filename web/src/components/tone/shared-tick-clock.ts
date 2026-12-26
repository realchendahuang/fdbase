"use client";

/* @tone-ui-primitive */

import * as React from "react";

/** Default foreground cadence for shared elapsed-time ticks (4Hz, zero per-card timers). */
export const SHARED_TICK_INTERVAL_MS = 250;

export type TickListener = (nowMs: number) => void;

export interface SharedTickClockOptions {
  intervalMs?: number;
  now?: () => number;
  getVisibilityState?: () => DocumentVisibilityState;
}

/**
 * App-wide singleton tick clock replacing per-card `setInterval` timers.
 * - Zero active timers when subscriber count is 0.
 * - Automatically pauses when `document.visibilityState === "hidden"`.
 * - Immediately emits a synchronized tick upon returning to `"visible"`.
 */
export class SharedTickClock {
  private readonly listeners = new Set<TickListener>();
  private readonly intervalMs: number;
  private readonly nowFn: () => number;
  private readonly getVisibilityState: () => DocumentVisibilityState;

  private timerId: ReturnType<typeof setInterval> | null = null;
  private visibilityBound = false;
  private lastTickMs: number;

  constructor(options: SharedTickClockOptions = {}) {
    this.intervalMs = Math.max(16, options.intervalMs ?? SHARED_TICK_INTERVAL_MS);
    this.nowFn = options.now ?? (() => Date.now());
    this.getVisibilityState =
      options.getVisibilityState ??
      (() => (typeof document !== "undefined" ? document.visibilityState : "visible"));
    this.lastTickMs = this.nowFn();
  }

  private readonly handleVisibilityChange = (): void => {
    if (this.listeners.size === 0) {
      this.stopTimer();
      return;
    }
    if (this.getVisibilityState() === "hidden") {
      this.stopTimer();
      return;
    }
    // Returning to foreground: sync immediately and resume interval.
    this.emitTick();
    this.startTimerIfNeeded();
  };

  private bindVisibility(): void {
    if (this.visibilityBound || typeof document === "undefined") return;
    document.addEventListener("visibilitychange", this.handleVisibilityChange);
    this.visibilityBound = true;
  }

  private unbindVisibility(): void {
    if (!this.visibilityBound || typeof document === "undefined") return;
    document.removeEventListener("visibilitychange", this.handleVisibilityChange);
    this.visibilityBound = false;
  }

  private emitTick(): void {
    this.lastTickMs = this.nowFn();
    for (const listener of this.listeners) {
      listener(this.lastTickMs);
    }
  }

  private startTimerIfNeeded(): void {
    if (this.timerId !== null) return;
    if (this.listeners.size === 0) return;
    if (this.getVisibilityState() === "hidden") return;
    this.timerId = setInterval(() => {
      if (this.getVisibilityState() === "hidden" || this.listeners.size === 0) {
        this.stopTimer();
        return;
      }
      this.emitTick();
    }, this.intervalMs);
  }

  private stopTimer(): void {
    if (this.timerId !== null) {
      clearInterval(this.timerId);
      this.timerId = null;
    }
  }

  /** Subscribes to shared ticks and returns an unsubscribe cleanup callback. */
  subscribe(listener: TickListener): () => void {
    this.listeners.add(listener);
    if (this.listeners.size === 1) {
      this.bindVisibility();
    }
    this.startTimerIfNeeded();
    return () => {
      this.listeners.delete(listener);
      if (this.listeners.size === 0) {
        this.stopTimer();
        this.unbindVisibility();
      }
    };
  }

  /** Manually triggers a visibility re-check (useful for deterministic tests). */
  syncVisibility(): void {
    this.handleVisibilityChange();
  }

  getNow(): number {
    return this.nowFn();
  }

  getLastTickMs(): number {
    return this.lastTickMs;
  }

  getSubscriberCount(): number {
    return this.listeners.size;
  }

  isRunning(): boolean {
    return this.timerId !== null;
  }

  dispose(): void {
    this.listeners.clear();
    this.stopTimer();
    this.unbindVisibility();
  }
}

/** App-wide singleton clock instance shared by all active reasoning/timer badges. */
export const sharedTickClock = new SharedTickClock();

/**
 * React hook subscribing to the global `SharedTickClock` only while `active` is true.
 * Inactive components hold 0 subscriptions and trigger 0 re-renders.
 */
export function useSharedTickClock(
  active: boolean,
  clock: SharedTickClock = sharedTickClock,
): number {
  const [nowMs, setNowMs] = React.useState<number>(() => clock.getNow());

  React.useEffect(() => {
    if (!active) return;
    setNowMs(clock.getNow());
    return clock.subscribe((tickMs) => {
      setNowMs(tickMs);
    });
  }, [active, clock]);

  return nowMs;
}
