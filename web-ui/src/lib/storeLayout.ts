// The Store's own look data: the icon and colour of a category chip, and the
// colour of a drawn cover (docs/specs/DESIGN.md # Store page). Colours here are
// data, so they are not tokens.
import type { Component } from "vue";
import {
  Code,
  FileText,
  Play,
  Shapes,
  Shield,
  Smile,
  Sparkles,
  SquareCheckBig,
  Users,
  Workflow,
} from "lucide-vue-next";

export interface CategoryLook {
  icon: Component;
  // color is missing for a category the box does not know.
  color?: string;
}

// The catalog will send each category's icon and colour later. This map is the
// fallback until then, and for a catalog that does not send them.
const CATEGORY_LOOKS: Record<string, CategoryLook> = {
  ai: { icon: Sparkles, color: "#8b5cf6" },
  personal: { icon: Smile, color: "#f59e0b" },
  media: { icon: Play, color: "#22a447" },
  documents: { icon: FileText, color: "#3b82f6" },
  productivity: { icon: SquareCheckBig, color: "#a21c7a" },
  "developer-tools": { icon: Code, color: "#2333c9" },
  security: { icon: Shield, color: "#5f8f96" },
  community: { icon: Users, color: "#ef4444" },
  automation: { icon: Workflow, color: "#0d9488" },
};

export function categoryLook(id: string): CategoryLook {
  const key = id.toLowerCase();
  // hasOwn, so an id such as "constructor" does not read from the prototype.
  return (Object.hasOwn(CATEGORY_LOOKS, key) && CATEGORY_LOOKS[key]) || { icon: Shapes };
}

// coverColor is the ground of a drawn cover. The same id always gets the same
// colour.
export function coverColor(id: string): string {
  let h = 0;
  for (let i = 0; i < id.length; i++) h = (h * 31 + id.charCodeAt(i)) >>> 0;
  return `hsl(${h % 360} 42% 38%)`;
}
