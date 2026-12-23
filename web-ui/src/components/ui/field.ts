// What a Field and the text controls share: the wiring a Field hands down, and
// the one look of a field box (docs/specs/DESIGN.md # Shared parts).
import { inject, type InjectionKey } from "vue";

export interface FieldState {
  id?: string;
  describedBy?: string;
  invalid: boolean;
  compact: boolean;
}

export const fieldKey: InjectionKey<FieldState> = Symbol("field");

// useField returns the surrounding Field's state, or null outside a Field.
export function useField(): FieldState | null {
  return inject(fieldKey, null);
}

export const controlClass =
  "block w-full rounded-xl border border-border bg-card text-foreground placeholder:text-muted-foreground focus:border-selection focus:outline-2 focus:-outline-offset-1 focus:outline-selection disabled:cursor-not-allowed disabled:opacity-60 aria-invalid:border-destructive";

// 44px, or 36px for a dense row. Text stays 16px on a phone, so iOS does not
// zoom the page on focus.
export function sizeClass(compact: boolean): string {
  return compact ? "h-9 px-3 text-base sm:text-sm" : "h-11 px-3.5 text-base sm:text-[0.9375rem]";
}
