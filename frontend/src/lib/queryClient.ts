import { QueryClient } from "@tanstack/react-query";

/** The app's one query client; also read outside React (lib/prefs getPref). */
export const queryClient = new QueryClient({
  defaultOptions: { queries: { staleTime: 30_000, refetchOnWindowFocus: false, retry: 1 } },
});
