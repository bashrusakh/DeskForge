import { ref, type Ref } from 'vue'
import { userList as fetchUsers } from '@/api/client'

export interface UserSummary {
  id: number
  username: string
}

export interface AllUsers {
  allUsers: Ref<UserSummary[]>
  getAllUsers: () => Promise<void>
}

// todo 缓存所有用户信息
export function loadAllUsers (): AllUsers {
  const allUsers = ref<UserSummary[]>([])
  const getAllUsers = async (): Promise<void> => {
    // Directory labels are background decoration; a denied read must not end the session.
    const res = await fetchUsers({ page_size: 9999 }, { skipAuthRedirect: true, skipErrorMessage: true }).catch(() => null)
    if (res) {
      // The API model marks these fields optional, but every listed user has
      // an identity and the selectors require one.
      allUsers.value = (res.data?.list ?? []) as UserSummary[]
    }
  }

  return {
    allUsers,
    getAllUsers,
  }

}
