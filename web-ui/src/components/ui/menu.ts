// What Menu and ContextMenu share: the item shape and the look (docs/specs/DESIGN.md # Shared parts).
import type { Component } from "vue";
import type { RouteLocationRaw } from "vue-router";

export type MenuItem =
  | { separator: true }
  | {
      separator?: false;
      label: string;
      icon?: Component;
      // One of: `to` (a page of the dashboard), `href` (a plain link), `action`.
      to?: RouteLocationRaw;
      href?: string;
      action?: () => void;
      danger?: boolean;
      disabled?: boolean;
    };

export const menuContentClass =
  "z-50 min-w-52 rounded-2xl border border-border bg-glass-strong p-1.5 text-foreground shadow-pop backdrop-blur-2xl motion-safe:animate-menu";

export const menuItemClass =
  "flex w-full cursor-pointer items-center gap-2.5 rounded-xl px-3 py-2.5 text-[0.9375rem] font-medium outline-none select-none data-[highlighted]:bg-muted data-[disabled]:pointer-events-none data-[disabled]:opacity-50";

export const menuDangerClass = "text-destructive data-[highlighted]:bg-destructive/10";

// In a right-click menu the current row is blue, or red for a danger row.
export const contextItemClass =
  "data-[highlighted]:bg-selection data-[highlighted]:text-accent-foreground";

export const contextDangerClass =
  "data-[highlighted]:bg-destructive data-[highlighted]:text-accent-foreground";

export const menuSeparatorClass = "mx-2 my-1.5 h-px bg-border";
