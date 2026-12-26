"use client";

import * as React from "react";

import { IME_POST_COMPOSITION_GUARD_MS } from "../../lib/tone-ux-timings.ts";

export interface ImeGuardCheckInput {
  composingRefCurrent: boolean;
  isComposing: boolean;
  keyCode: number;
  key: string;
  lastCompositionEndMs: number;
  nowMs: number;
  postGuardMs?: number;
}

/**
 * Pure 4-layer CJK / Safari-WebKit IME check:
 * 1. Explicit composition lifecycle ref (`compositionstart` -> `compositionend`)
 * 2. Native `KeyboardEvent.isComposing`
 * 3. Legacy / WebKit `keyCode === 229`
 * 4. Safari/WebKit trailing-frame Enter guard (`<= 16ms` after `compositionend`)
 */
export function isImeEnterBlocked(input: ImeGuardCheckInput): boolean {
  if (input.composingRefCurrent) return true;
  if (input.isComposing) return true;
  if (input.keyCode === 229) return true;

  const postGuardMs = input.postGuardMs ?? IME_POST_COMPOSITION_GUARD_MS;
  if (
    input.key === "Enter" &&
    Number.isFinite(input.lastCompositionEndMs) &&
    input.nowMs >= input.lastCompositionEndMs &&
    input.nowMs - input.lastCompositionEndMs <= postGuardMs
  ) {
    return true;
  }
  return false;
}

export interface UseImeGuardOptions {
  /** Injectable clock for deterministic testing; defaults to `Date.now`. */
  now?: () => number;
  /** Trailing-frame Enter guard window after `compositionend`; defaults to 16ms. */
  postGuardMs?: number;
}

export interface UseImeGuardReturn {
  onCompositionStart: () => void;
  onCompositionEnd: () => void;
  isBlockedByIme: (e: React.KeyboardEvent<unknown> | KeyboardEvent) => boolean;
  isComposingNow: () => boolean;
  reset: () => void;
}

/**
 * 4-layer CJK IME & Safari/WebKit trailing-frame Enter guard hook.
 */
export function useImeGuard(options: UseImeGuardOptions = {}): UseImeGuardReturn {
  const { now = () => Date.now(), postGuardMs = IME_POST_COMPOSITION_GUARD_MS } = options;
  const composingRef = React.useRef(false);
  const lastCompositionEndMsRef = React.useRef<number>(Number.NEGATIVE_INFINITY);
  const nowRef = React.useRef(now);
  nowRef.current = now;

  const onCompositionStart = React.useCallback(() => {
    composingRef.current = true;
  }, []);

  const onCompositionEnd = React.useCallback(() => {
    composingRef.current = false;
    lastCompositionEndMsRef.current = nowRef.current();
  }, []);

  const isBlockedByIme = React.useCallback(
    (e: React.KeyboardEvent<unknown> | KeyboardEvent): boolean => {
      const native = "nativeEvent" in e ? e.nativeEvent : e;
      const keyCode = typeof e.keyCode === "number" && e.keyCode !== 0 ? e.keyCode : native.keyCode;
      const isComposing =
        Boolean(native.isComposing) || Boolean((e as { isComposing?: boolean }).isComposing);
      return isImeEnterBlocked({
        composingRefCurrent: composingRef.current,
        isComposing,
        keyCode,
        key: e.key,
        lastCompositionEndMs: lastCompositionEndMsRef.current,
        nowMs: nowRef.current(),
        postGuardMs,
      });
    },
    [postGuardMs],
  );

  const isComposingNow = React.useCallback(() => composingRef.current, []);

  const reset = React.useCallback(() => {
    composingRef.current = false;
    lastCompositionEndMsRef.current = Number.NEGATIVE_INFINITY;
  }, []);

  return {
    onCompositionStart,
    onCompositionEnd,
    isBlockedByIme,
    isComposingNow,
    reset,
  };
}
