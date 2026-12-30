// The words for the deploys of a built app (#727).
import type { Deploy } from "./api";

export function deployEnded(d: Deploy): boolean {
  return !["copying", "waiting", "building", "starting"].includes(d.state);
}

// The deploy a page is about: the one that runs now, before one that waits, or
// else the last one. The list has the newest first.
export function currentDeploy(all: Deploy[]): Deploy | null {
  return [...all].reverse().find((d) => !deployEnded(d)) ?? null;
}
export function shownDeploy(all: Deploy[]): Deploy | null {
  return currentDeploy(all) ?? all[0] ?? null;
}

// The step a deploy is at, for the line under its title.
export function deployStep(d: Deploy): string {
  switch (d.state) {
    case "copying":
      return "Copying the folder…";
    case "waiting":
      return "Waiting for another build to finish…";
    case "building":
      return "Building the app…";
    case "starting":
      return "Starting the new version…";
    case "live":
      return "Published";
    case "cancelled":
      return "Cancelled";
    case "replaced":
      return "Skipped, because you published again";
    default:
      return "Failed";
  }
}
