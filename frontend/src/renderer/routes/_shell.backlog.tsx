import { createFileRoute } from "@tanstack/react-router";
import { BacklogPage } from "../components/backlog/BacklogPage";

export const Route = createFileRoute("/_shell/backlog")({ component: BacklogPage });
