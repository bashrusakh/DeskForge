import { ref, reactive, watch } from 'vue'
import { list as fetchUsers } from '@/api/user'

// todo 缓存所有用户信息
export function loadAllUsers () {
  const allUsers = ref([])
  const getAllUsers = async () => {
    // Directory labels are background decoration; a denied read must not end the session.
    const res = await fetchUsers({ page_size: 9999 }, { skipAuthRedirect: true, skipErrorMessage: true }).catch(_ => false)
    if (res) {
      allUsers.value = res.data.list
    }
  }

  return {
    allUsers,
    getAllUsers,
  }

}

