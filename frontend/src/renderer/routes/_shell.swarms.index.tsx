import { createFileRoute } from "@tanstack/react-router";
import { SwarmsView } from "../components/swarms/SwarmsView";

export const Route = createFileRoute("/_shell/swarms/")({ component: SwarmsView });
