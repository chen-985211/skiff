#import <AppKit/AppKit.h>
#include <stdint.h>

void closeMain(uintptr_t handle) {
    [(NSWindow *)handle performClose:nil];
}

static NSStatusBarButton *findButton(NSView *view) {
    if ([view isKindOfClass:[NSStatusBarButton class]]) return (NSStatusBarButton *)view;
    for (NSView *child in view.subviews) {
        NSStatusBarButton *button = findButton(child);
        if (button) return button;
    }
    return nil;
}

static NSStatusBarButton *statusButton(void) {
    for (NSWindow *window in NSApp.windows) {
        NSStatusBarButton *button = findButton(window.contentView);
        if (button) return button;
    }
    return nil;
}

int hasStatusItem(void) { return statusButton() != nil; }

// Press the real status button and choose the item from the menu AppKit tracks.
// Looking only inside this fixture's windows needs no system accessibility grant.
int chooseStatusItem(int quit) {
    NSStatusBarButton *button = statusButton();
    if (!button) return 0;
    NSString *title = quit ? @"Quit Skiff" : @"Show Main Window";
    __block BOOL handled = NO;
    NSNotificationCenter *center = NSNotificationCenter.defaultCenter;
    id observer = [center addObserverForName:NSMenuDidBeginTrackingNotification object:nil
        queue:nil usingBlock:^(NSNotification *note) {
            NSMenu *menu = note.object;
            NSInteger i = [menu indexOfItemWithTitle:title];
            CFRunLoopPerformBlock(CFRunLoopGetMain(), (__bridge CFStringRef)NSEventTrackingRunLoopMode, ^{
                [menu cancelTracking];
                if (i >= 0) {
                    [menu performActionForItemAtIndex:i];
                    handled = YES;
                }
            });
            CFRunLoopWakeUp(CFRunLoopGetMain());
        }];
    [button performClick:nil];
    [center removeObserver:observer];
    return handled;
}
