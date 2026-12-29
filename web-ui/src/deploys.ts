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

// What an agent needs to know about each failure the app's own files can fix.
const FIXES: Record<string, string> = {
  no_dockerfile:
    "The folder has no Dockerfile. Add one at the top of the folder that builds the app and starts it.",
  too_big:
    "The app is too big. Add a .dockerignore, build in two stages, and use a small base image. The folder can have up to 1 GB and 200,000 files, and the built image up to 4 GB.",
  build: "A step of the Dockerfile failed. The end of the build log is below.",
  memory: "The build ran out of memory on a small server. Make the build use less memory.",
  timeout: "The build took more than 20 minutes. Make it faster.",
  port: "The hosting does not know which port the app listens on. Add one EXPOSE line to the Dockerfile with that port.",
  no_answer:
    "The app starts but does not answer on its port. Make it listen on 0.0.0.0, on the port in the Dockerfile's EXPOSE line.",
  stopped: "The app stops right after it starts. What it wrote is at the end of the log below.",
  start: "The new version did not start. The end of the log is below.",
};

export function canPrompt(d: Deploy): boolean {
  return d.state === "failed" && !!FIXES[d.failed_kind ?? ""];
}

// agentPrompt is what the user pastes to their coding agent.
export function agentPrompt(folder: string, d: Deploy, log: string): string {
  const end = log.trim().split("\n").slice(-60).join("\n");
  return [
    `I host the app in ~/${folder} on moose, which builds its Dockerfile and runs the image. The last publish failed.`,
    FIXES[d.failed_kind ?? ""] ?? d.message ?? "",
    "The rules: one Dockerfile at the top of the folder, one EXPOSE line, listen on 0.0.0.0, keep all data that must survive in /moose/data, and set a USER that is not root when the app allows it.",
    "Fix the files in the folder. I publish it again myself.",
    end ? `The end of the log:\n\n${end}` : "",
  ]
    .filter(Boolean)
    .join("\n\n");
}
