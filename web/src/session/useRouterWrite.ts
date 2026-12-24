// useRouterWrite.ts -- a write to the model router whose answer is the router
// itself: setting the trigger, activating a version (ModelRouterPanel.tsx,
// ModelRouterParts.tsx).
import { useMutation, useQueryClient } from '@tanstack/react-query'

import type { ModelRouter } from '@narvi/contracts/rest-dtos'

import { ApiError } from '../api/http'
import { modelRouterQueryKeys } from '../api/queryKeys'

/** useRouterWrite runs a write whose answer is the router: it is what the page then shows, and the readout is read again. A 409 or a 404 means another administrator acted first, so the router is read again. */
export function useRouterWrite<A>(write: (arg: A) => Promise<ModelRouter>, onSettled: () => void) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: write,
    onSuccess: async (router) => {
      await queryClient.cancelQueries({ queryKey: modelRouterQueryKeys.detail() })
      queryClient.setQueryData(modelRouterQueryKeys.detail(), router)
      void queryClient.invalidateQueries({ queryKey: modelRouterQueryKeys.readouts() })
      onSettled()
    },
    onError: (error) => {
      if (error instanceof ApiError && (error.status === 409 || error.status === 404)) {
        void queryClient.invalidateQueries({ queryKey: modelRouterQueryKeys.detail() })
        onSettled()
      }
    },
  })
}
