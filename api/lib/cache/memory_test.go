package cache

import (
	"fmt"
	"testing"
	"time"
)

func TestMemorySet(t *testing.T) {
	mc := NewMemoryCache(0)
	t.Cleanup(mc.stopEviction)
	err := mc.Set("123", "44567", 0)
	if err != nil {
		fmt.Println(err.Error())
		t.Fatalf("")
	}
}

func TestMemoryGet(t *testing.T) {
	mc := NewMemoryCache(0)
	t.Cleanup(mc.stopEviction)
	mc.Set("123", "44567", 0)
	res := ""
	err := mc.Get("123", &res)
	fmt.Println("res", res)
	if err != nil {
		t.Fatalf(" %s", err.Error())
	}
	if res != "44567" {
		t.Fatalf("")
	}

}

func TestMemorySetExpGet(t *testing.T) {
	mc := NewMemoryCache(0)
	t.Cleanup(mc.stopEviction)
	mc.Set("1", "10", 10)
	mc.Set("2", "5", 5)
	err := mc.Set("3", "3", 3)
	if err != nil {
		t.Fatalf("")
	}

	res := ""
	err = mc.Get("3", &res)
	if err != nil {
		t.Fatalf("%s", err.Error())
	}
	fmt.Println("res 3", res)
	time.Sleep(4 * time.Second)
	//res = ""
	err = mc.Get("3", &res)
	if err != nil {
		t.Fatalf("%s", err.Error())
	}
	fmt.Println("res 3", res)
	err = mc.Get("2", &res)
	if err != nil {
		t.Fatalf("%s", err.Error())
	}
	fmt.Println("res 2", res)
	err = mc.Get("1", &res)
	if err != nil {
		t.Fatalf("%s", err.Error())
	}
	fmt.Println("res 1", res)

}
func TestMemoryLru(t *testing.T) {
	mc := NewMemoryCache(18)
	t.Cleanup(mc.stopEviction)
	mc.Set("1", "1111", 10)
	mc.Set("2", "2222", 5)
	//，2
	mc.Get("1", nil)
	err := mc.Set("3", "", 3)
	if err != nil {
		//t.Fatalf("")
	}

	res := ""
	err = mc.Get("3", &res)
	if err != nil {
		t.Fatalf("%s", err.Error())
	}
	fmt.Println("res3", res)
	res = ""
	err = mc.Get("2", &res)
	if err != nil {
		t.Fatalf("%s", err.Error())
	}
	fmt.Println("res2", res)
	res = ""
	err = mc.Get("1", &res)
	if err != nil {
		t.Fatalf("%s", err.Error())
	}
	fmt.Println("res1", res)

}
func BenchmarkMemorySet(b *testing.B) {
	mc := NewMemoryCache(0)
	b.Cleanup(mc.stopEviction)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		key := fmt.Sprintf("key%d", i)
		value := fmt.Sprintf("value%d", i)
		mc.Set(key, value, 1000)
	}
}
