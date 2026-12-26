/**
 * Tone UI / HCI v2.0 Interaction Timing Constants (ADR-0017 PR-04).
 *
 * Single source of truth for coyote-time guards, CJK IME trailing-frame guards,
 * approval typing protection, hitstop confirmation, and ledger self-healing windows.
 */

/** Manual Stop -> Send pointer coyote-time guard (prevents accidental double-click send). */
export const STOP_MANUAL_COYOTE_MS = 500;

/** Natural stream-end -> Send pointer coyote-time guard (cursor racing to click Stop). */
export const STOP_NATURAL_COYOTE_MS = 350;

/** Active typing guard protecting newly popped approval cards from accidental keyboard rejection. */
export const APPROVAL_TYPING_GUARD_MS = 1500;

/** Alias for idle window before clarify/approval hotkeys unlock after composer typing. */
export const CLARIFY_HOTKEY_IDLE_MS = 1500;

/** Safari/WebKit trailing-frame Enter guard right after compositionend (1 frame @ 60Hz). */
export const IME_POST_COMPOSITION_GUARD_MS = 16;

/** Micro-pause hitstop confirmation after decisive user action. */
export const HITSTOP_CONFIRM_MS = 45;

/** Timeout before optimistic approval UI rolls back if RPC has not settled. */
export const APPROVAL_OPTIMISTIC_ROLLBACK_MS = 15_000;

/** Turn collapse/snap-fold duration for settled turns. */
export const TURN_SNAP_FOLD_MS = 150;

/** Debounce interval for @mention / slash-command queries in composer. */
export const MENTION_DEBOUNCE_MS = 120;

/** Safe-triangle grace window when moving pointer across submenu boundaries. */
export const SUBMENU_SAFE_TRIANGLE_MS = 160;

/** Self-healing VanishGuard retention window (10 minutes). */
export const VANISH_GUARD_WINDOW_MS = 600_000;

/** Patience ceiling before a stuck "stopping" state resets back to idle. */
export const STOP_PATIENCE_MS = 10_000;

export const TONE_UX_TIMINGS = Object.freeze({
  STOP_SEND_GUARD_MS: STOP_MANUAL_COYOTE_MS,
  NATURAL_END_GUARD_MS: STOP_NATURAL_COYOTE_MS,
  COMPOSER_TYPING_IDLE_MS: APPROVAL_TYPING_GUARD_MS,
  STOP_MANUAL_COYOTE_MS,
  STOP_NATURAL_COYOTE_MS,
  APPROVAL_TYPING_GUARD_MS,
  CLARIFY_HOTKEY_IDLE_MS,
  IME_POST_COMPOSITION_GUARD_MS,
  HITSTOP_MS: HITSTOP_CONFIRM_MS,
  HITSTOP_CONFIRM_MS,
  APPROVAL_RPC_TIMEOUT_MS: APPROVAL_OPTIMISTIC_ROLLBACK_MS,
  APPROVAL_OPTIMISTIC_ROLLBACK_MS,
  TURN_SNAP_FOLD_MS,
  MENTION_DEBOUNCE_MS,
  SUBMENU_COYOTE_GRACE_MS: SUBMENU_SAFE_TRIANGLE_MS,
  SUBMENU_SAFE_TRIANGLE_MS,
  VANISH_GUARD_WINDOW_MS,
  STOP_PATIENCE_MS,
} as const);

export type ToneUxTimings = typeof TONE_UX_TIMINGS;
