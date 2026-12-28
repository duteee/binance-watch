import React from "react";
import { createRoot } from "react-dom/client";
import { QueryClientProvider } from "@tanstack/react-query";
import App from "./App";
import { installClientLogCapture } from "./lib/logger";
import { createTerminalClient } from "./lib/queryClient";
import "./index.css";

const qc = createTerminalClient();

installClientLogCapture();

createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <QueryClientProvider client={qc}>
      <App />
    </QueryClientProvider>
  </React.StrictMode>
);
