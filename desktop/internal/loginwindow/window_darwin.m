#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#import "_cgo_export.h"

// This browser has no Wails bindings, shared cookie store or filesystem access.
// The isolated WebKit world makes the two same-origin requests. No cookies,
// credentials or page script are passed to the main panel.
@interface ControllerLogin : NSObject <WKNavigationDelegate, NSWindowDelegate>
@property uintptr_t handle;
@property BOOL logout;
@property BOOL exchanging;
@property (strong) NSDictionary *config;
@property (strong) NSWindow *window;
@property (strong) WKWebView *web;
@end

static ControllerLogin *active;
static WKWebsiteDataStore *loginStore;
static NSString *loginOrigin;

@implementation ControllerLogin
- (void)finish:(int)status response:(NSString *)body {
    if (active != self) return;
    if (!self.logout && status == 0) {
        loginStore = self.web.configuration.websiteDataStore;
        loginOrigin = self.config[@"browserOrigin"];
    }
    self.web.navigationDelegate = nil;
    [self.web stopLoading];
    self.window.delegate = nil;
    [self.window close];
    controllerLoginDone(self.handle, (char *)body.UTF8String, status);
    active = nil;
}

- (void)start {
    WKWebViewConfiguration *options = [WKWebViewConfiguration new];
    if (self.logout) {
        if (!loginStore || ![loginOrigin isEqual:self.config[@"browserOrigin"]]) {
            [self finish:0 response:@""];
            return;
        }
        options.websiteDataStore = loginStore;
        loginStore = nil;
        loginOrigin = nil;
        options.defaultWebpagePreferences.allowsContentJavaScript = NO;
    } else {
        options.websiteDataStore = WKWebsiteDataStore.nonPersistentDataStore;
    }
    self.web = [[WKWebView alloc] initWithFrame:NSMakeRect(0, 0, 540, 620) configuration:options];
    self.web.navigationDelegate = self;
    if (!self.logout) {
        self.window = [[NSWindow alloc] initWithContentRect:self.web.frame
            styleMask:NSWindowStyleMaskTitled|NSWindowStyleMaskClosable|NSWindowStyleMaskResizable
            backing:NSBackingStoreBuffered defer:NO];
        self.window.releasedWhenClosed = NO;
        self.window.delegate = self;
        self.window.contentView = self.web;
        [self.window center];
        [self.window makeKeyAndOrderFront:nil];
    }
    NSURL *url = [NSURL URLWithString:self.config[self.logout ? @"logoutUrl" : @"loginUrl"]];
    [self.web loadRequest:[NSURLRequest requestWithURL:url]];
}

- (void)windowWillClose:(NSNotification *)notification {
    self.window = nil;
    [self finish:1 response:nil];
}

- (void)webView:(WKWebView *)view decidePolicyForNavigationAction:(WKNavigationAction *)action
        decisionHandler:(void (^)(WKNavigationActionPolicy))reply {
    NSURL *url = action.request.URL;
    BOOL allowed = [url.scheme isEqual:@"https"] && !url.user && !url.password;
    if (self.logout && ![url.absoluteString isEqual:self.config[@"logoutUrl"]]) {
        reply(WKNavigationActionPolicyCancel);
        [self finish:0 response:@""];
        return;
    }
    if (action.targetFrame.isMainFrame && allowed) self.window.title = [@"登录 · " stringByAppendingString:url.host];
    reply(allowed ? WKNavigationActionPolicyAllow : WKNavigationActionPolicyCancel);
    if (!allowed && action.targetFrame.isMainFrame) [self finish:2 response:nil];
}

- (void)webView:(WKWebView *)view decidePolicyForNavigationResponse:(WKNavigationResponse *)response
        decisionHandler:(void (^)(WKNavigationResponsePolicy))reply {
    if (self.logout && response.isForMainFrame) {
        NSInteger status = ((NSHTTPURLResponse *)response.response).statusCode;
        reply(WKNavigationResponsePolicyCancel);
        [self finish:((status >= 200 && status < 400) || status == 401) ? 0 : 2 response:@""];
        return;
    }
    reply(WKNavigationResponsePolicyAllow);
}

- (void)webView:(WKWebView *)view didFinishNavigation:(WKNavigation *)navigation {
    if (self.logout || self.exchanging) return;
    NSURL *target = [NSURL URLWithString:self.config[@"loginCompletionUrl"]];
    NSURL *url = view.URL;
    if (![url.scheme isEqual:target.scheme] || ![url.host isEqual:target.host] ||
        ![(url.port ?: @443) isEqual:(target.port ?: @443)] || ![url.path isEqual:target.path]) return;
    self.exchanging = YES;
    NSDictionary *args = @{@"completion":target.absoluteString, @"probe":self.config[@"browserSessionUrl"],
                           @"exchange":self.config[@"tokenUrl"]};
    NSString *script =
        @"const expected = new URL(completion);"
         "if (location.origin !== expected.origin || location.pathname !== expected.pathname) throw Error();"
         "const opts = {mode:'same-origin',credentials:'same-origin',redirect:'error',cache:'no-store',headers:{Accept:'application/json'}};"
         "const session = await fetch(probe, opts);"
         "if (![200,202].includes(session.status)) throw Error();"
         "const res = await fetch(exchange, opts);"
         "if (!res.ok) throw Error();"
         "const text = await res.text(); if(text.length>65536) throw Error();"
         "const {id_token,refresh_token} = JSON.parse(text);"
         "return JSON.stringify({id_token,refresh_token});";
    [view callAsyncJavaScript:script arguments:args inFrame:nil inContentWorld:WKContentWorld.defaultClientWorld
        completionHandler:^(id value, NSError *error) {
            if (error || ![value isKindOfClass:NSString.class]) [self finish:2 response:nil];
            else [self finish:0 response:value];
        }];
}
- (void)webView:(WKWebView *)view didFailNavigation:(WKNavigation *)nav withError:(NSError *)err {
    if (err.code != NSURLErrorCancelled) [self finish:2 response:nil];
}
- (void)webView:(WKWebView *)view didFailProvisionalNavigation:(WKNavigation *)nav withError:(NSError *)err {
    if (err.code != NSURLErrorCancelled) [self finish:2 response:nil];
}
- (void)webViewWebContentProcessDidTerminate:(WKWebView *)view { [self finish:2 response:nil]; }
@end

void controllerLogin(uintptr_t handle, const char *config, int logout) {
    @autoreleasepool {
        NSData *data = [NSData dataWithBytes:config length:strlen(config)];
        dispatch_async(dispatch_get_main_queue(), ^{
            if (active) { controllerLoginDone(handle, NULL, 2); return; }
            active = [ControllerLogin new];
            active.handle = handle;
            active.logout = logout;
            active.config = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
            [active start];
        });
    }
}

void controllerCancel(uintptr_t handle) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (active.handle == handle) [active finish:1 response:nil];
    });
}
