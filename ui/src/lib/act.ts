import { toast } from 'sonner'
import { errorMessage } from './http'

/** 做一件事：成功了弹 done，没成弹原因。返回做成了没有 */
export async function act(f: () => unknown, done?: string): Promise<boolean> {
  try {
    await f()
    if (done) toast.success(done)
    return true
  } catch (e) {
    toast.error(errorMessage(e))
    return false
  }
}

/** 给确认框用的：没成时弹原因，并让确认框留着 */
export const actOrStay = (f: () => unknown, done?: string) => async () => {
  if (!(await act(f, done))) throw new Error()
}
