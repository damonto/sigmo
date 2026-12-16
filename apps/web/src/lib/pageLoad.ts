import { ref } from 'vue'

/** An older tab can lose a lazy chunk after a new deployment. Never reload automatically. */
export const pageLoadFailed = ref(false)
