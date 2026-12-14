package main

/*
#cgo CFLAGS: -x objective-c -mmacosx-version-min=10.14
#cgo LDFLAGS: -framework AppKit

#import <AppKit/AppKit.h>

// "Fill from Passwords…": macOS has no API to read credentials from password
// managers, but native fields tagged username/password get system AutoFill
// (Apple Passwords plus enabled provider extensions such as 1Password and
// Bitwarden). The user fills the fields, copies a value and pastes it into a
// field they chose in the VM. We never type into the VM: we can't see what is
// focused there. Copies are marked concealed/transient and cleared after 60s.

static NSString *const kConcealedType = @"org.nspasteboard.ConcealedType";
static NSString *const kTransientType = @"org.nspasteboard.TransientType";
static const int64_t kClipboardClearSeconds = 60;

@interface HelixPasswordPanelController : NSObject <NSWindowDelegate>
@property (strong) NSPanel *panel;
@property (strong) NSTextField *usernameField;
@property (strong) NSSecureTextField *passwordField;
@property (strong) NSTextField *statusLabel;
@end

@implementation HelixPasswordPanelController

- (instancetype)init {
	self = [super init];
	if (!self) return nil;

	NSRect frame = NSMakeRect(0, 0, 380, 190);
	self.panel = [[NSPanel alloc] initWithContentRect:frame
		styleMask:(NSWindowStyleMaskTitled | NSWindowStyleMaskClosable)
		backing:NSBackingStoreBuffered
		defer:NO];
	self.panel.title = @"Fill from Passwords";
	self.panel.releasedWhenClosed = NO;
	self.panel.floatingPanel = YES;
	self.panel.delegate = self;

	NSView *content = self.panel.contentView;

	NSTextField *hint = [NSTextField wrappingLabelWithString:
		@"Pick a login from the AutoFill suggestions (Apple Passwords, "
		 "1Password, …). Copy a value, click the field in the agent desktop "
		 "and press Cmd+V."];
	hint.frame = NSMakeRect(16, 130, 348, 48);
	hint.font = [NSFont systemFontOfSize:11];
	hint.textColor = [NSColor secondaryLabelColor];
	[content addSubview:hint];

	self.usernameField = [[NSTextField alloc] initWithFrame:NSMakeRect(16, 96, 230, 24)];
	self.usernameField.placeholderString = @"Username";
	[content addSubview:self.usernameField];

	self.passwordField = [[NSSecureTextField alloc] initWithFrame:NSMakeRect(16, 62, 230, 24)];
	self.passwordField.placeholderString = @"Password";
	[content addSubview:self.passwordField];

	if (@available(macOS 11.0, *)) {
		self.usernameField.contentType = NSTextContentTypeUsername;
		self.passwordField.contentType = NSTextContentTypePassword;
	}

	NSButton *copyUser = [NSButton buttonWithTitle:@"Copy username"
		target:self action:@selector(copyUsername:)];
	copyUser.frame = NSMakeRect(252, 94, 116, 28);
	[content addSubview:copyUser];

	NSButton *copyPass = [NSButton buttonWithTitle:@"Copy password"
		target:self action:@selector(copyPassword:)];
	copyPass.frame = NSMakeRect(252, 60, 116, 28);
	[content addSubview:copyPass];

	self.statusLabel = [NSTextField labelWithString:@""];
	self.statusLabel.frame = NSMakeRect(16, 20, 348, 20);
	self.statusLabel.font = [NSFont systemFontOfSize:11];
	self.statusLabel.textColor = [NSColor secondaryLabelColor];
	[content addSubview:self.statusLabel];

	return self;
}

- (void)copyConcealed:(NSString *)value label:(NSString *)label {
	if (value.length == 0) {
		self.statusLabel.stringValue = [NSString stringWithFormat:@"%@ is empty.", label];
		return;
	}
	NSPasteboard *pb = [NSPasteboard generalPasteboard];
	[pb clearContents];
	[pb setString:value forType:NSPasteboardTypeString];
	// Marker types (nspasteboard.org): clipboard managers skip these items.
	[pb setData:[NSData data] forType:kConcealedType];
	[pb setData:[NSData data] forType:kTransientType];
	NSInteger count = [pb changeCount];

	// Clear after a timeout, but only if nothing else was copied since.
	dispatch_after(dispatch_time(DISPATCH_TIME_NOW, kClipboardClearSeconds * NSEC_PER_SEC),
		dispatch_get_main_queue(), ^{
			NSPasteboard *p = [NSPasteboard generalPasteboard];
			if ([p changeCount] == count) {
				[p clearContents];
			}
		});

	self.statusLabel.stringValue = [NSString stringWithFormat:
		@"%@ copied. Clipboard clears in %lld s.", label, kClipboardClearSeconds];
}

- (void)copyUsername:(id)sender {
	[self copyConcealed:self.usernameField.stringValue label:@"Username"];
}

- (void)copyPassword:(id)sender {
	[self copyConcealed:self.passwordField.stringValue label:@"Password"];
}

- (void)show {
	self.usernameField.stringValue = @"";
	self.passwordField.stringValue = @"";
	self.statusLabel.stringValue = @"";
	[self.panel center];
	[NSApp activateIgnoringOtherApps:YES];
	[self.panel makeKeyAndOrderFront:nil];
	// Focusing the password field makes macOS show the AutoFill popup
	// (Apple Passwords plus provider extensions like 1Password). It only
	// appears if the panel is already key, so focus on a later run-loop turn.
	dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 150 * NSEC_PER_MSEC), dispatch_get_main_queue(), ^{
		[self.panel makeFirstResponder:nil];
		[self.panel makeFirstResponder:self.passwordField];
	});
}

// Don't keep credentials around in a hidden window.
- (void)windowWillClose:(NSNotification *)notification {
	self.usernameField.stringValue = @"";
	self.passwordField.stringValue = @"";
}

@end

static HelixPasswordPanelController *_passwordPanel = nil;

static void showPasswordPanel(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		if (_passwordPanel == nil) {
			_passwordPanel = [[HelixPasswordPanelController alloc] init];
		}
		[_passwordPanel show];
	});
}
*/
import "C"

// ShowPasswordPanel opens the native "Fill from Passwords…" panel.
func (a *App) ShowPasswordPanel() {
	C.showPasswordPanel()
}
