"use client";

import * as React from "react";

import {
  APPROVAL_TYPING_GUARD_MS,
  STOP_MANUAL_COYOTE_MS,
  STOP_NATURAL_COYOTE_MS,
  STOP_PATIENCE_MS,
} from "../../lib/tone-ux-timings.ts";

export interface UseStopSendCoyoteGuardOptions {
  /** Whether the current thread is actively streaming a response. */
  streaming: boolean;
  /** Optional thread identifier; switching threads clears any active coyote window. */
  threadId?: string;
  /** Pointer guard after manual Stop click (default: 500ms). */
  manualGuardMs?: number;
  /** Pointer guard after natural stream completion (default: 350ms). */
  naturalGuardMs?: number;
  /** Patience timeout before a stuck stopping state resets (default: 10000ms). */
  stopPatienceMs?: number;
  /** Injectable clock for deterministic tests; defaults to `Date.now`. */
  now?: () => number;
}

export interface UseStopSendCoyoteGuardReturn {
  /** Call when the user explicitly clicks Stop to arm the 500ms manual coyote guard. */
  markManualStop: () => void;
  /** True while pointer clicks on the Send button should be ignored. */
  isPointerSendBlocked: () => boolean;
  /** True when a pointer click is allowed to submit. */
  canTriggerPointerSubmit: () => boolean;
  /** Keyboard Enter is NEVER blocked by pointer Stop->Send coyote windows. */
  canTriggerKeyboardSubmit: () => true;
  /** True when manual stop has been waiting longer than `stopPatienceMs`. */
  isStopPatienceExceeded: () => boolean;
  /** Clears any active guard window. */
  resetGuard: () => void;
}

/**
 * Dual-layer Stop -> Send coyote-time guard:
 * - Manual Stop -> 500ms pointer guard
 * - Natural stream end -> 350ms pointer guard
 * - Keyboard Enter -> NEVER blocked by pointer coyote windows
 * - Thread switch -> immediately clears previous thread's guard window
 */
export function useStopSendCoyoteGuard(
  options: UseStopSendCoyoteGuardOptions,
): UseStopSendCoyoteGuardReturn {
  const {
    streaming,
    threadId,
    manualGuardMs = STOP_MANUAL_COYOTE_MS,
    naturalGuardMs = STOP_NATURAL_COYOTE_MS,
    stopPatienceMs = STOP_PATIENCE_MS,
    now = () => Date.now(),
  } = options;

  const nowRef = React.useRef(now);
  nowRef.current = now;

  const prevStreamingRef = React.useRef(streaming);
  const prevThreadIdRef = React.useRef(threadId);
  const manualStopPendingRef = React.useRef(false);
  const manualStopAtRef = React.useRef<number>(Number.NEGATIVE_INFINITY);
  const guardUntilRef = React.useRef<number>(0);

  // Thread switch isolation: clear stale guard synchronously during render.
  if (prevThreadIdRef.current !== threadId) {
    prevThreadIdRef.current = threadId;
    manualStopPendingRef.current = false;
    manualStopAtRef.current = Number.NEGATIVE_INFINITY;
    guardUntilRef.current = 0;
    prevStreamingRef.current = streaming;
  }

  // Detect streaming true -> false transition synchronously so immediate clicks are guarded.
  if (prevStreamingRef.current && !streaming) {
    const currentNow = nowRef.current();
    const duration = manualStopPendingRef.current ? manualGuardMs : naturalGuardMs;
    guardUntilRef.current = Math.max(guardUntilRef.current, currentNow + duration);
    manualStopPendingRef.current = false;
    manualStopAtRef.current = Number.NEGATIVE_INFINITY;
  } else if (!prevStreamingRef.current && streaming) {
    manualStopPendingRef.current = false;
    manualStopAtRef.current = Number.NEGATIVE_INFINITY;
  }
  prevStreamingRef.current = streaming;

  const markManualStop = React.useCallback(() => {
    const currentNow = nowRef.current();
    manualStopPendingRef.current = true;
    manualStopAtRef.current = currentNow;
    guardUntilRef.current = Math.max(guardUntilRef.current, currentNow + manualGuardMs);
  }, [manualGuardMs]);

  const isPointerSendBlocked = React.useCallback((): boolean => {
    return nowRef.current() < guardUntilRef.current;
  }, []);

  const canTriggerPointerSubmit = React.useCallback((): boolean => {
    return nowRef.current() >= guardUntilRef.current;
  }, []);

  const canTriggerKeyboardSubmit = React.useCallback((): true => true, []);

  const isStopPatienceExceeded = React.useCallback((): boolean => {
    if (!manualStopPendingRef.current || !Number.isFinite(manualStopAtRef.current)) {
      return false;
    }
    return nowRef.current() - manualStopAtRef.current >= stopPatienceMs;
  }, [stopPatienceMs]);

  const resetGuard = React.useCallback(() => {
    manualStopPendingRef.current = false;
    manualStopAtRef.current = Number.NEGATIVE_INFINITY;
    guardUntilRef.current = 0;
  }, []);

  return {
    markManualStop,
    isPointerSendBlocked,
    canTriggerPointerSubmit,
    canTriggerKeyboardSubmit,
    isStopPatienceExceeded,
    resetGuard,
  };
}

/**
 * Pure helper checking whether the user typed in the composer within the last
 * `APPROVAL_TYPING_GUARD_MS` (1500ms), protecting pop-in approval cards from
 * accidental keyboard rejection/confirmation.
 */
export function isWithinApprovalTypingGuard(
  lastTypingAtMs: number,
  nowMs: number,
  guardMs = APPROVAL_TYPING_GUARD_MS,
): boolean {
  if (!Number.isFinite(lastTypingAtMs) || lastTypingAtMs <= 0) return false;
  return nowMs >= lastTypingAtMs && nowMs - lastTypingAtMs < guardMs;
}

export interface UseApprovalTypingGuardOptions {
  guardMs?: number;
  now?: () => number;
}

export interface UseApprovalTypingGuardReturn {
  recordTypingActivity: () => void;
  isTypingGuardActive: () => boolean;
  shouldBlockApprovalShortcut: (key?: string) => boolean;
  canExecuteApprovalAction: (source: "keyboard" | "pointer") => boolean;
  resetTypingGuard: () => void;
}

/**
 * 1500ms typing guard preventing accidental approval rejection/confirmation
 * when an approval card pops in while the user is actively typing.
 */
export function useApprovalTypingGuard(
  options: UseApprovalTypingGuardOptions = {},
): UseApprovalTypingGuardReturn {
  const { guardMs = APPROVAL_TYPING_GUARD_MS, now = () => Date.now() } = options;
  const nowRef = React.useRef(now);
  nowRef.current = now;
  const lastTypingAtRef = React.useRef<number>(Number.NEGATIVE_INFINITY);

  const recordTypingActivity = React.useCallback(() => {
    lastTypingAtRef.current = nowRef.current();
  }, []);

  const isTypingGuardActive = React.useCallback((): boolean => {
    return isWithinApprovalTypingGuard(lastTypingAtRef.current, nowRef.current(), guardMs);
  }, [guardMs]);

  const shouldBlockApprovalShortcut = React.useCallback(
    (_key?: string): boolean => {
      return isWithinApprovalTypingGuard(lastTypingAtRef.current, nowRef.current(), guardMs);
    },
    [guardMs],
  );

  const canExecuteApprovalAction = React.useCallback(
    (source: "keyboard" | "pointer"): boolean => {
      if (source === "pointer") return true;
      return !isWithinApprovalTypingGuard(lastTypingAtRef.current, nowRef.current(), guardMs);
    },
    [guardMs],
  );

  const resetTypingGuard = React.useCallback(() => {
    lastTypingAtRef.current = Number.NEGATIVE_INFINITY;
  }, []);

  return {
    recordTypingActivity,
    isTypingGuardActive,
    shouldBlockApprovalShortcut,
    canExecuteApprovalAction,
    resetTypingGuard,
  };
}
