import { ref, reactive, watch } from 'vue'
import { userList as fetchUsers } from '@/api/client'

// todo 缓存所有用户信息
export function loadAllUsers () {
  /** @type {import('vue').Ref<Array<{ id: number, username: string }>>} */
  const allUsers = ref([])
  const getAllUsers = async () => {
    const res = await fetchUsers({ page_size: 9999 }).catch(_ => false)
    if (res) {
      allUsers.value = res.data.list
    }
  }

  return {
    allUsers,
    getAllUsers,
  }

}

