// The Store's own look data: the icon and colour of a category chip, and the
// colour of a drawn cover (docs/specs/DESIGN.md # Store page). Colours here are
// data, so they are not tokens.
import type { Component } from "vue";
import { Shapes, Users, Workflow } from "lucide-vue-next";
import ai from "@/assets/category-icons/ai.svg";
import developerTools from "@/assets/category-icons/developer-tools.svg";
import documents from "@/assets/category-icons/documents.svg";
import media from "@/assets/category-icons/media.svg";
import personal from "@/assets/category-icons/personal.svg";
import productivity from "@/assets/category-icons/productivity.svg";
import security from "@/assets/category-icons/security.svg";

// A category has the designer's own coloured icon (`src`), or a Lucide icon with
// a colour. color is missing for a category the box does not know.
export type CategoryLook = { src: string } | { src?: undefined; icon: Component; color?: string };

// The catalog will send each category's icon and colour later. This map is the
// fallback until then, and for a catalog that does not send them.
const CATEGORY_LOOKS: Record<string, CategoryLook> = {
  ai: { src: ai },
  personal: { src: personal },
  media: { src: media },
  documents: { src: documents },
  productivity: { src: productivity },
  "developer-tools": { src: developerTools },
  security: { src: security },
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
