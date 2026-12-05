package chat

import "testing"

func notice(t *testing.T, line string) (Message, bool) {
	t.Helper()
	l, ok := parseLine(line)
	if !ok {
		t.Fatalf("строка не разобрана: %s", line)
	}
	return noticeFrom(l)
}

func TestNoticeResubWithMessage(t *testing.T) {
	m, ok := notice(t, `@display-name=Viewer;emotes=25:6-10;id=n1;login=viewer;msg-id=resub;msg-param-cumulative-months=12;msg-param-should-share-streak=1;msg-param-streak-months=4;msg-param-sub-plan=2000;room-id=42;system-msg=Viewer\ssubscribed\sat\sTier\s2.;tmi-sent-ts=1700000000000;user-id=7 :tmi.twitch.tv USERNOTICE #Chan :Hello Kappa`)
	if !ok || m.Notice == nil {
		t.Fatal("resub должен приниматься")
	}
	n := m.Notice
	if n.Kind != NoticeResub || n.Tier != "2" || n.Months != 12 || n.Streak != 4 || n.Text != "Viewer subscribed at Tier 2." {
		t.Fatalf("%+v", n)
	}
	if m.ID != "n1" || m.Channel != "chan" || m.Login != "viewer" || m.DisplayName != "Viewer" || m.UserID != "7" || m.RoomID != "42" || m.Timestamp != 1700000000000 || m.Text != "Hello Kappa" {
		t.Fatalf("%+v", m)
	}
	if len(m.Parts) != 2 || m.Parts[0].Text != "Hello " || m.Parts[1].Emote != "25" {
		t.Fatalf("сообщение зрителя режется на смайлы: %+v", m.Parts)
	}
}

func TestNoticeResubStreakHiddenUnlessShared(t *testing.T) {
	m, ok := notice(t, `@display-name=V;id=n;login=v;msg-id=resub;msg-param-cumulative-months=3;msg-param-should-share-streak=0;msg-param-streak-months=2;msg-param-sub-plan=Prime;system-msg=x :tmi.twitch.tv USERNOTICE #c`)
	if !ok || m.Notice.Streak != 0 || m.Notice.Tier != "prime" || m.Text != "" || m.Notice.Months != 3 {
		t.Fatalf("%v %+v", ok, m.Notice)
	}
}

func TestNoticeSubGifts(t *testing.T) {
	m, ok := notice(t, `@display-name=Gifter;id=g1;login=gifter;msg-id=subgift;msg-param-months=3;msg-param-recipient-display-name=Lucky;msg-param-sub-plan=1000;system-msg=Gifter\sgifted :tmi.twitch.tv USERNOTICE #c`)
	if !ok || m.Notice.Kind != NoticeSubGift || m.Notice.Recipient != "Lucky" || m.Notice.Count != 1 || m.Notice.Tier != "1" || m.Notice.Months != 3 {
		t.Fatalf("%v %+v", ok, m.Notice)
	}
	// получатели массовой раздачи отдельными сообщениями не приходят
	if _, ok := notice(t, `@display-name=Gifter;id=g2;login=gifter;msg-id=subgift;msg-param-community-gift-id=777;msg-param-recipient-display-name=Lucky;msg-param-sub-plan=1000 :tmi.twitch.tv USERNOTICE #c`); ok {
		t.Fatal("подарок из массовой раздачи должен подавляться")
	}
	m, ok = notice(t, `@display-name=Gifter;id=g3;login=gifter;msg-id=submysterygift;msg-param-mass-gift-count=5;msg-param-sub-plan=2000;system-msg=Gifter\sis\sgifting :tmi.twitch.tv USERNOTICE #c`)
	if !ok || m.Notice.Kind != NoticeSubMysteryGift || m.Notice.Count != 5 || m.Notice.Tier != "2" {
		t.Fatalf("%v %+v", ok, m.Notice)
	}
}

func TestNoticeRaidUsesRaider(t *testing.T) {
	m, ok := notice(t, `@display-name=Whoever;id=r1;login=whoever;msg-id=raid;msg-param-displayName=Raider;msg-param-login=raider;msg-param-viewerCount=33;system-msg=33\sraiders :tmi.twitch.tv USERNOTICE #c`)
	if !ok || m.Notice.Kind != NoticeRaid || m.Notice.Count != 33 || m.Login != "raider" || m.DisplayName != "Raider" {
		t.Fatalf("%v %+v %+v", ok, m, m.Notice)
	}
}

func TestNoticeWatchStreak(t *testing.T) {
	m, ok := notice(t, `@display-name=TwitchDev;id=w1;login=twitchdev;msg-id=viewermilestone;msg-param-category=watch-streak;msg-param-id=a872953b;msg-param-value=3;room-id=197886470;system-msg=TwitchDev\swatched\s3\sconsecutive\sstreams\sthis\smonth :tmi.twitch.tv USERNOTICE #twitchrivals`)
	if !ok || m.Notice.Kind != NoticeWatchStreak || m.Notice.Streak != 3 || m.Notice.Text != "TwitchDev watched 3 consecutive streams this month" || m.Channel != "twitchrivals" {
		t.Fatalf("%v %+v", ok, m.Notice)
	}
	// другие вехи не показываем
	if _, ok := notice(t, `@id=w2;login=x;msg-id=viewermilestone;msg-param-category=other;msg-param-value=3 :tmi.twitch.tv USERNOTICE #c`); ok {
		t.Fatal("неизвестная категория вехи пропускается")
	}
}

func TestNoticeSkipsOthersAndFallsBackToText(t *testing.T) {
	for _, line := range []string{
		`@id=a;login=x;msg-id=announcement :tmi.twitch.tv USERNOTICE #c :hi`,
		`@id=b;login=x;msg-id=modiversary;msg-param-months=3 :tmi.twitch.tv USERNOTICE #c`,
		`@id=c;login=x;msg-id=sub :tmi.twitch.tv PRIVMSG #c :hi`,
		`@id=d;login=x;msg-id=sub :tmi.twitch.tv USERNOTICE x`,
	} {
		if _, ok := notice(t, line); ok {
			t.Fatalf("должно пропускаться: %s", line)
		}
	}
	// без system-msg текст строится сам
	m, ok := notice(t, `@display-name=Fan;id=s1;login=fan;msg-id=sub;msg-param-sub-plan=1000 :tmi.twitch.tv USERNOTICE #c`)
	if !ok || m.Notice.Text != "Fan subscribed" {
		t.Fatalf("%v %+v", ok, m.Notice)
	}
}
