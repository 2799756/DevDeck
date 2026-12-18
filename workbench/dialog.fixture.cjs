// 用测试提供的选择模拟浏览器关闭确认框。
exports.mockDialog = function mockDialog(choose) {
  const fields = {}
  const dialog = {
    querySelector(key) { return fields[key] ??= {} },
    showModal() {
      this.returnValue = choose(fields['#confirmMessage'].textContent) ? 'accept' : 'cancel'
      this.onclose()
    },
  }
  return { getElementById: () => dialog }
}
