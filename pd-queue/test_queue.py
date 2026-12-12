"""Offline tests. Run with Python 3, Chromium and Playwright. No real PD process."""
from pathlib import Path
import shutil
import unittest

from playwright.sync_api import sync_playwright

HTML = (Path(__file__).parent / 'mutagen/1/help.html').read_text(encoding='utf-8-sig')
ROOT = 'http://127.0.0.1:48123'
A, B = 'a' * 64, 'b' * 64


class QueueTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.runner = sync_playwright().start()
        cls.browser = cls.runner.chromium.launch(executable_path=shutil.which('chromium'))

    @classmethod
    def tearDownClass(cls):
        cls.browser.close()
        cls.runner.stop()

    def setUp(self):
        self.page = self.browser.new_page()
        self.page.set_default_timeout(3000)
        self.requests, self.errors = [], []
        self.response, self.status = '', 200
        self.page.on('pageerror', lambda error: self.errors.append(str(error)))
        self.page.route('**/*', self.respond)
        self.page.goto(ROOT + '/1/help.html')
        self.accept = True
        self.page.on('dialog', lambda d: d.accept() if self.accept else d.dismiss())

    def respond(self, route):
        req = route.request
        if req.url.endswith('/1/help.html'):
            return route.fulfill(content_type='text/html;charset=utf-8', body=HTML)
        self.requests.append((req.method, req.url, req.post_data))
        if self.status == 0:
            return route.abort()
        route.fulfill(status=self.status, content_type='application/xml', body=self.response)

    def tearDown(self):
        self.page.close()
        self.assertEqual(self.errors, [])

    def add(self, text):
        self.page.fill('#input', text, timeout=20000)
        self.page.click('#add')

    def test_many_results(self):
        samples = '\n'.join('ファイル doc%05d @user=test 9,121 %064x' % (i,i) for i in range(10000))
        self.page.eval_on_selector('#input', '''(input,text) => {
            const data = new DataTransfer();
            data.setData("text/plain", text);
            input.dispatchEvent(new ClipboardEvent("paste", {clipboardData:data, cancelable:true}));
        }''', samples)
        self.assertEqual(self.page.input_value('#input'), '')
        self.add(('%064X' % 255) + '\ninvalid\n' + A+' '+B)
        p = self.page
        self.assertEqual(p.inner_text('#count'), '10000 件')
        self.assertIn('重複 1 件', p.inner_text('#report'))
        self.assertIn('2 行', p.inner_text('#report'))
        self.assertEqual(p.locator('#rows tr').count(), 60)
        p.click('#more')
        self.assertIn('doc00060', p.inner_text('#rows tr:first-child'))
        p.fill('#filter', 'DOC09999')
        p.wait_for_selector('#rows tr:only-child')
        self.assertTrue(p.is_disabled('#send'))
        p.click('#rows button:text-is("先頭へ")')
        self.assertEqual(p.inner_text('#hash'), '%064x' % 9999)
        self.assertIn('9,121 B', p.inner_text('#next'))
        self.assertEqual(self.requests, [])

    def test_priority_and_exact_budget(self):
        p = self.page
        self.add('large 21,474,836,481 '+A+'\nsmall 5,368,709,120 '+B)
        p.fill('#budget', '200')
        self.assertTrue(p.is_disabled('#send'))
        p.click('#rows button:text-is("先頭へ")')
        p.fill('#budget', '5.5')
        p.fill('#used', '0.5')
        self.assertTrue(p.is_enabled('#send'))
        p.fill('#used', '0.500000001')
        self.assertTrue(p.is_disabled('#send'))
        for invalid in ('-1', '4e1', '', '39', '40.5'):
            p.fill('#unity', invalid)
            self.assertTrue(p.is_disabled('#send'))
        p.fill('#unity', '40')
        p.fill('#used','0')
        p.click('#send')
        p.wait_for_selector('#release:enabled')
        self.assertTrue(p.is_disabled('#send'))
        self.assertTrue(p.is_disabled('#rows button:text-is("先頭へ")'))
        self.assertEqual(self.requests, [('POST', ROOT+'/menu2','text='+B+'&menu2=2')])
        p.click('#release')
        self.assertEqual(p.inner_text('#hash'), A)
        self.assertTrue(p.is_disabled('#send'))

    def test_xml_size_and_matching_id(self):
        self.add(A)
        p = self.page
        self.assertTrue(p.is_disabled('#send'))
        xml = '<kashin><identification>\n<id>{}</id><name>n</name><size>512</size></identification></kashin>'
        self.response = xml.format(B)
        p.click('#lookup')
        p.wait_for_selector('#result:has-text("取得できません")')
        self.assertTrue(p.is_disabled('#send'))
        self.response = xml.format(A.upper())
        p.click('#lookup')
        p.wait_for_selector('#send:enabled')
        self.assertEqual(self.requests, [('GET',ROOT+'/'+A+'.xml',None)]*2)
        self.add('513 '+A)
        self.assertTrue(p.is_disabled('#send'))
        self.assertIn('不一致', p.inner_text('#report'))
        p.click('#export')
        self.assertEqual(p.input_value('#input'), '? '+A)

    def test_failure_requires_explicit_reset(self):
        self.add('512 '+A)
        p = self.page
        for code in [500, 0]:
            self.status = code
            p.click('#send')
            p.wait_for_selector('#retry:enabled')
            self.assertIn('再送前',p.inner_text('#result'))
            self.assertTrue(p.is_disabled('#send'))
            p.click('#retry')
            self.assertTrue(p.is_enabled('#send'))
        self.assertEqual(len(self.requests),2)

    def test_standalone_untrusted_input(self):
        p = self.page
        p.goto('https://example.invalid/1/help.html')
        self.add('<img src=x onerror=alert(1)> 1 '+A)
        self.assertEqual(p.locator('img').count(),0)
        self.assertTrue(p.is_disabled('#send'))
        self.assertTrue(p.is_disabled('#lookup'))
        self.assertEqual(self.requests,[])

    def test_cancel_does_not_submit(self):
        self.add('one 42 '+A)
        self.accept = False
        self.page.click('#send')
        self.assertEqual(self.requests, [])
        self.assertTrue(self.page.is_enabled('#send'))

    def test_help_switch(self):
        self.add(A)
        self.page.click('#help')
        self.page.wait_for_selector('#docs iframe.main')
        self.page.click('#help')
        self.assertEqual(self.page.inner_text('#hash'), A)
        self.assertEqual(self.page.locator('iframe').count(), 2)


if __name__ == '__main__':
    unittest.main()
