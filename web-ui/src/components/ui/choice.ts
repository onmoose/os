// The one look of a choice card: a row or tile the person picks, such as an
// account, a service or a folder (docs/specs/DESIGN.md # Shared parts).
export const choiceBaseClass =
  "relative flex w-full items-center gap-3 rounded-xl bg-card px-4 py-3.5 text-left ring-1 ring-border ring-inset";

// A card that is a button. Add choiceSelectedClass to the chosen one, through
// cn() so it replaces the thin ring.
export const choiceClass = `${choiceBaseClass} cursor-pointer transition-colors hover:bg-panel focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection`;
export const choiceSelectedClass = "ring-2 ring-selection";

// A card that is a <label> around a radio: it shows the choice by itself.
export const choiceLabelClass = `${choiceBaseClass} cursor-pointer transition-colors hover:bg-panel has-checked:ring-2 has-checked:ring-selection`;
